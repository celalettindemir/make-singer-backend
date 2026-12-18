package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/credit"
	"github.com/makeasinger/api/internal/deletionmark"
	"github.com/makeasinger/api/internal/model"
	"github.com/makeasinger/api/internal/service"
	"github.com/makeasinger/api/internal/websocket"
)

// errJobCanceled: the job was canceled before the paid call; the worker
// refunds and ends the task without an error.
var errJobCanceled = errors.New("the job was canceled")

// maxStemSize: download limit for a single stem file.
const maxStemSize = 50 << 20

// errOwnerDeleted: the job owner's account was deleted; the job stops
// without charging and without writing files.
var errOwnerDeleted = errors.New("the job owner's account was deleted")

// ownerDeleted checks the job owner's deletion mark. If the checker is nil
// no check is made.
func ownerDeleted(ctx context.Context, d deletionmark.Checker, ownerID string) (bool, error) {
	if d == nil {
		return false, nil
	}
	return d.IsDeleted(ctx, ownerID)
}

// ownerCanWrite returns nil if the job owner's account still exists. It
// returns errOwnerDeleted if the account is deleted, or the check error if
// the check fails.
func ownerCanWrite(ctx context.Context, d deletionmark.Checker, ownerID string) error {
	deleted, err := ownerDeleted(ctx, d, ownerID)
	if err != nil {
		return fmt.Errorf("could not check the account status: %w", err)
	}
	if deleted {
		return errOwnerDeleted
	}
	return nil
}

// RenderWorker processes render jobs
type RenderWorker struct {
	renderService   *service.RenderService
	music           client.MusicGenerator
	r2Client        client.StorageClient
	hub             *websocket.Hub
	downloader      *http.Client
	pollInterval    time.Duration
	deletionChecker deletionmark.Checker // nil: no check
	credits         credit.Spender       // nil: no credit accounting
	guideAudio      client.GuideAudio    // nil: vocal renders skip the analysis
	coverWeights    CoverWeights         // hum cover weights
	isLastAttempt   func(context.Context) bool
	now             func() time.Time // test seam; nil is time.Now

	// afterStatusCheck is a test seam called after the attempt-start status
	// check, to commit a cancel in the gap before the claim.
	afterStatusCheck func()
}

// NewRenderWorker creates a new render worker
func NewRenderWorker(renderService *service.RenderService, music client.MusicGenerator, r2Client client.StorageClient, hub *websocket.Hub, deletionChecker deletionmark.Checker) *RenderWorker {
	return &RenderWorker{
		renderService:   renderService,
		music:           music,
		r2Client:        r2Client,
		hub:             hub,
		downloader:      &http.Client{Timeout: 30 * time.Second},
		pollInterval:    5 * time.Second,
		deletionChecker: deletionChecker,
		isLastAttempt:   asynqIsLastAttempt,
	}
}

// WithPollInterval sets the Suno poll spacing. With the callback waker on, the
// poll is only a safety net, so main passes a long interval.
func (w *RenderWorker) WithPollInterval(d time.Duration) *RenderWorker {
	w.pollInterval = d
	return w
}

// WithCredits turns on credit accounting: the final failure of a job and a
// job canceled before its first attempt refund the render debit. A nil
// spender keeps the worker free of credits.
func (w *RenderWorker) WithCredits(s credit.Spender) *RenderWorker {
	w.credits = s
	return w
}

// ProcessTask handles render task processing
func (w *RenderWorker) ProcessTask(ctx context.Context, t *asynq.Task) error {
	var taskPayload struct {
		JobID   string          `json:"jobId"`
		Payload json.RawMessage `json:"payload"`
	}

	if err := json.Unmarshal(t.Payload(), &taskPayload); err != nil {
		return fmt.Errorf("failed to unmarshal task payload: %w", err)
	}

	jobID := taskPayload.JobID
	log.Printf("Starting render job: %s", jobID)

	var payload model.RenderJobPayload
	if err := json.Unmarshal(taskPayload.Payload, &payload); err != nil {
		// A payload that cannot be decoded never will; the op is unknown
		// but the ledger refund ignores it.
		err = fmt.Errorf("failed to unmarshal render payload: %w: %w", err, asynq.SkipRetry)
		w.failFinal(ctx, jobID, credit.OpRenderMix, "Invalid payload", err)
		return err
	}
	op := service.RenderOperation(payload.StemMode)
	if payload.Alternate != nil {
		op = credit.OpRenderAlternate
	}

	// A job canceled while queued must not reach Suno. Its cancel already
	// refunded; the refund here is a no-op then (one row per jobId), and it
	// covers a cancel whose own refund failed.
	status, err := w.renderService.JobStatus(ctx, jobID)
	if err != nil {
		log.Printf("Job %s: could not read the status: %v", jobID, err)
		w.failFinal(ctx, jobID, op, "Render failed", err)
		return fmt.Errorf("could not read the job status: %w", err)
	}
	switch status {
	case model.JobStatusCanceled:
		log.Printf("Job %s was canceled before it started; skipping", jobID)
		w.refundRender(ctx, op, jobID)
		return nil
	case model.JobStatusSucceeded, model.JobStatusFailed:
		// A redelivered task of a finished job (e.g. a crash after
		// CompleteJob, before the ack): nothing to run, nothing to refund.
		log.Printf("Job %s is already %s; skipping the redelivery", jobID, status)
		return nil
	}

	if w.afterStatusCheck != nil {
		w.afterStatusCheck()
	}

	// Check if Suno client is configured
	if w.music == nil || !w.music.IsConfigured() {
		return w.processWithMock(ctx, jobID, op, &payload)
	}

	return w.processWithSuno(ctx, jobID, op, &payload)
}

// processWithSuno handles real rendering using Suno API
func (w *RenderWorker) processWithSuno(ctx context.Context, jobID string, op credit.Operation, payload *model.RenderJobPayload) error {
	var claimStatus model.JobStatus
	progress := func(p int, step string) { w.updateProgress(ctx, jobID, p, step) }
	claim := func() (bool, error) {
		claimed, st, err := w.renderService.ClaimRun(ctx, jobID)
		claimStatus = st
		return claimed, err
	}
	generate := w.generateWithSuno
	if payload.Alternate != nil {
		generate = w.generateAlternate
	}
	result, err := generate(ctx, payload, progress, claim)
	if errors.Is(err, errJobCanceled) {
		// Only a canceled job is refunded; a job that finished meanwhile
		// (succeeded/failed) already has its outcome.
		if claimStatus == model.JobStatusCanceled {
			log.Printf("Job %s was canceled before the Suno call; skipping", jobID)
			w.refundRender(ctx, op, jobID)
		} else {
			log.Printf("Job %s is already %s; skipping", jobID, claimStatus)
		}
		return nil
	}
	if err != nil {
		log.Printf("Job %s: render failed: %v", jobID, err)
		w.failFinal(ctx, jobID, op, "Render failed", err)
		return err
	}

	if err := w.renderService.CompleteJob(ctx, jobID, result); err != nil {
		// The Suno fee was paid; a retry would rerun the job and charge again.
		err = fmt.Errorf("could not save the result: %w: %w", err, asynq.SkipRetry)
		w.failFinal(ctx, jobID, op, "Failed to save result", err)
		return err
	}

	// URLs are generated fresh for publishing; the record keeps the key.
	resp, err := w.renderService.BuildResult(ctx, result)
	if err != nil {
		log.Printf("Job %s: could not generate the stem URL: %v", jobID, err)
		// Same reason: the paid generation finished and a retry would charge again.
		err = fmt.Errorf("could not generate the stem URL: %w: %w", err, asynq.SkipRetry)
		w.failFinal(ctx, jobID, op, "Could not generate the stem URL", err)
		return err
	}
	w.hub.BroadcastComplete(jobID, resp)
	log.Printf("Render job %s completed", jobID)
	return nil
}

// generateWithSuno generates on Suno and transfers the stems to R2. It does
// not touch renderService or the hub; progress is reported via a callback.
//
// Retry: once GenerateMusic succeeds, credits are spent. Every later error is
// wrapped with asynq.SkipRetry; otherwise asynq would rerun the job and
// charge Suno again (4 x 62 credits with MaxRetry(3)).
func (w *RenderWorker) generateWithSuno(ctx context.Context, payload *model.RenderJobPayload, progress func(int, string), claim func() (bool, error)) (result *model.RenderResultRecord, retErr error) {
	if w.r2Client == nil {
		return nil, fmt.Errorf("storage is not configured, Suno was not called: %w", asynq.SkipRetry)
	}

	// BEFORE the paid call: if the owner/project cannot form a key, the
	// stems cannot be uploaded and 62 credits are wasted.
	if _, err := client.UserKey("stems", payload.OwnerID, payload.ProjectID, "x.mp3"); err != nil {
		return nil, fmt.Errorf("job owner/project does not fit the key, Suno was not called: %w: %w", err, asynq.SkipRetry)
	}

	// The mode is resolved BEFORE the paid call: if the focus instrument
	// cannot be mapped, 12 credits must not be spent and then fail.
	mode, _, err := stemPlan(payload)
	if err != nil {
		return nil, fmt.Errorf("invalid stem setting, Suno was not called: %w: %w", err, asynq.SkipRetry)
	}

	// BEFORE the paid call: a vocal job needs the Suno separation calls.
	vocalSep, err := w.vocalSeparator(payload)
	if err != nil {
		return nil, fmt.Errorf("vocal render unavailable, Suno was not called: %w: %w", err, asynq.SkipRetry)
	}
	vocal := vocalSep != nil
	// BEFORE the paid call: a hum render needs the cover call, a vocal and a
	// signed URL of the hum.
	var cover client.CoverGenerator
	var humURL string
	if payload.Hum != nil {
		if cover, humURL, err = w.coverPlan(ctx, payload, vocal); err != nil {
			return nil, err
		}
	}
	analyze := w.analyzeVocal(payload)
	if vocal && payload.GuideAnalysis && !analyze {
		log.Printf("Render: vocal analysis requested but audio-service is not configured; skipping it")
	}

	// BEFORE the paid call: Suno is not charged for a deleted account.
	// A check error can be retried (nothing is charged yet); a deleted
	// owner is permanent.
	if err := ownerCanWrite(ctx, w.deletionChecker, payload.OwnerID); err != nil {
		if errors.Is(err, errOwnerDeleted) {
			return nil, fmt.Errorf("suno was not called: %w: %w", err, asynq.SkipRetry)
		}
		return nil, fmt.Errorf("suno was not called: %w", err)
	}

	progress(5, "Building music prompt...")
	req := &client.GenerateMusicRequest{
		Style:        buildMusicStyle(payload),
		Title:        fmt.Sprintf("%s instrumental", payload.Brief.Genre),
		Instrumental: true,
	}
	if vocal {
		req.Title = payload.Vocal.Title
		if req.Title == "" {
			req.Title = fmt.Sprintf("%s song", payload.Brief.Genre)
		}
		req.Instrumental = false
		req.Lyrics = client.SunoLyrics(payload.Vocal.Sections)
		req.VocalGender = payload.Vocal.Voice.SunoGender()
	}

	if cover != nil {
		progress(10, "Building the song from the hum...")
	} else {
		progress(10, "Generating music...")
	}
	// The last check before the paid call. It is atomic against a cancel:
	// after it returns true, a cancel counts as a running-cancel.
	claimed, err := claim()
	if err != nil {
		return nil, fmt.Errorf("could not claim the job, suno was not called: %w", err)
	}
	if !claimed {
		return nil, errJobCanceled
	}
	var taskID string
	if cover != nil {
		audioW, styleW := w.coverWeights.For(payload.Hum.Fidelity)
		taskID, err = cover.UploadCover(ctx, &client.UploadCoverRequest{
			UploadURL:   humURL,
			Style:       req.Style,
			Title:       req.Title,
			Lyrics:      req.Lyrics,
			VocalGender: req.VocalGender,
			AudioWeight: audioW,
			StyleWeight: styleW,
		})
	} else {
		taskID, err = w.music.GenerateMusic(ctx, req)
	}
	if err != nil {
		if errors.Is(err, client.ErrCoverRejected) {
			// A permanent rejection: nothing was charged and a retry would be
			// rejected again, so fail (and refund) at once.
			return nil, fmt.Errorf("music generation failed: %w: %w", err, asynq.SkipRetry)
		}
		return nil, fmt.Errorf("music generation failed: %w", err)
	}
	// A panic is also an error: asynq catches it and RETRIES the job, and
	// Suno is charged again. A panic after the fee is paid is converted to
	// SkipRetry.
	defer func() {
		if r := recover(); r != nil {
			result = nil
			retErr = charged("render panic", fmt.Errorf("%v", r))
		}
	}()

	progress(30, "Waiting for music generation...")
	track, err := w.music.WaitMusic(ctx, taskID, w.pollInterval, 10*time.Minute)
	if err != nil {
		return nil, charged("music generation failed", err)
	}
	generatedAt := w.clock()
	log.Printf("Render: suno task %s, audio %s", taskID, track.ID)

	result, err = w.generateFromTrack(ctx, payload, taskID, track, progress)
	if err != nil {
		return nil, err
	}
	// The unused second track is kept for the first extra version: only a
	// paid mix + vocal generation that is neither a hum cover nor itself an
	// alternate has one to offer.
	if vocal && mode == model.StemModeMix && payload.Hum == nil && payload.Alternate == nil && track.SecondID != "" {
		result.Alternate = &model.AlternateTrackRecord{TaskID: taskID, AudioID: track.SecondID, GeneratedAt: generatedAt}
	}
	return result, nil
}

// charged marks an error on the paid path: a retry would pay Suno again.
func charged(what string, err error) error {
	return fmt.Errorf("%s: %w: %w", what, err, asynq.SkipRetry)
}

// generateFromTrack is the part of a render after the track exists: it
// separates, times the lyrics, uploads and finishes the vocal. It is shared
// by the normal render (a fresh generation) and the alternate (the stored
// second track). Everything here is on the paid path: every error is
// SkipRetry, a panic too.
func (w *RenderWorker) generateFromTrack(ctx context.Context, payload *model.RenderJobPayload, taskID string, track *client.Track, progress func(int, string)) (result *model.RenderResultRecord, retErr error) {
	// A panic is also an error: asynq catches it and RETRIES the job, and
	// Suno is charged again. A panic after the fee is paid is converted to
	// SkipRetry.
	defer func() {
		if r := recover(); r != nil {
			result = nil
			retErr = charged("render panic", fmt.Errorf("%v", r))
		}
	}()
	mode, focusName, err := stemPlan(payload)
	if err != nil {
		return nil, charged("invalid stem setting", err)
	}
	vocalSep, err := w.vocalSeparator(payload)
	if err != nil {
		return nil, charged("vocal render unavailable", err)
	}
	vocal := vocalSep != nil
	analyze := w.analyzeVocal(payload)

	// If Suno returns no duration, it is estimated from the structure.
	duration := track.Duration
	if duration <= 0 {
		duration = estimateDuration(payload)
	}

	var stems []client.Stem
	var vocalURL string
	switch mode {
	case model.StemModeMix:
		if track.AudioURL == "" {
			return nil, charged("mix render failed", errors.New("suno did not return a track URL"))
		}
		if !vocal {
			// The generation is instrumental; the track itself is the single stem, no splitting.
			stems = []client.Stem{{Instrument: model.InstrumentMix, URL: track.AudioURL}}
			break
		}
		progress(60, "Separating vocals...")
		sep, err := w.separate(ctx, vocalSep, func() (string, error) {
			return vocalSep.SeparateVocal(ctx, taskID, track.ID)
		}, "suno task "+taskID+", audio "+track.ID)
		if err != nil {
			return nil, charged("vocal separation failed", err)
		}
		vocalURL = sep.VocalURL
		stems = []client.Stem{{Instrument: model.InstrumentMix, URL: sep.InstrumentalURL}}

	case model.StemModeFocus:
		progress(60, "Isolating instrument...")
		isolateID, err := w.music.IsolateStem(ctx, taskID, track.ID, focusName)
		if err != nil {
			return nil, charged("instrument isolation failed", err)
		}
		progress(75, "Waiting for instrument isolation...")
		isolated, err := w.music.WaitIsolated(ctx, isolateID, w.pollInterval, 5*time.Minute)
		if err != nil {
			return nil, charged("instrument isolation failed", err)
		}
		log.Printf("Render: isolation task %s", isolateID)
		rest := isolated.RemoveURL
		if vocal {
			// The rest still carries the vocal; it is separated from it.
			progress(80, "Separating vocals...")
			sep, err := w.separate(ctx, vocalSep, func() (string, error) {
				return vocalSep.SeparateVocalURL(ctx, isolated.RemoveURL)
			}, "rest of isolation "+isolateID)
			if err != nil {
				return nil, charged("vocal separation failed", err)
			}
			vocalURL, rest = sep.VocalURL, sep.InstrumentalURL
		}
		stems = []client.Stem{
			{Instrument: *payload.FocusInstrument, URL: isolated.ExtractURL},
			{Instrument: model.InstrumentRest, URL: rest},
		}

	default: // stems
		progress(60, "Splitting stems...")
		stemTaskID, err := w.music.SplitStems(ctx, taskID, track.ID)
		if err != nil {
			return nil, charged("stem splitting failed", err)
		}
		progress(75, "Waiting for stem separation...")
		log.Printf("Render: stem split task %s", stemTaskID)
		stems, vocalURL, err = w.music.WaitStems(ctx, stemTaskID, w.pollInterval, 5*time.Minute)
		if err != nil {
			return nil, charged("stem splitting failed", err)
		}
		if len(stems) == 0 {
			return nil, charged("stem splitting failed", errors.New("suno returned no instrument stems"))
		}
		if vocal && vocalURL == "" {
			return nil, charged("stem splitting failed", errors.New("suno returned no vocal stem"))
		}
	}

	// Word timings only place the lyrics; a failure leaves them unplaced.
	var timeline []model.LyricTimelineSection
	var words []client.AlignedWord
	if vocal {
		progress(85, "Timing lyrics...")
		if words, err = vocalSep.TimestampedLyrics(ctx, taskID, track.ID); err != nil {
			log.Printf("Render: word timings failed (suno task %s), no lyric timeline: %v", taskID, err)
			words = nil
		} else if timeline = BuildLyricTimeline(payload.Vocal.Sections, words, duration); timeline == nil {
			log.Printf("Render: word timings did not map to the lyrics (suno task %s), no lyric timeline", taskID)
		}
	}

	progress(90, "Uploading stems...")
	var take *vocalTake
	if vocal {
		fullURL := ""
		if analyze && mode == model.StemModeStems {
			fullURL = track.AudioURL
		}
		if take, err = w.storeVocal(ctx, payload, vocalURL, fullURL); err != nil {
			return nil, charged("vocal upload failed", err)
		}
	}
	records, err := w.uploadStems(ctx, payload.OwnerID, payload.ProjectID, stems, duration)
	if err != nil {
		return nil, charged("stem upload failed", err)
	}
	if take != nil {
		vocalRec := model.StemResultRecord{
			ID:           take.id,
			Instrument:   model.InstrumentVocal,
			FileKey:      take.key,
			Duration:     duration,
			WaveformData: generateWaveform(100),
		}
		records = append([]model.StemResultRecord{vocalRec}, records...)
	}

	result = w.generateResult(payload, mode, duration, records)
	result.LyricTimeline = timeline
	if analyze {
		// The alignment reference: Suno's full track in the stems tier,
		// otherwise the instrumental stem (mix, or the rest in focus),
		// which is the last one.
		ref := take.instKey
		if ref == "" {
			ref = result.Stems[len(result.Stems)-1].FileKey
		}
		var shift int
		result.Guide, shift = w.finishVocal(ctx, payload, take, ref, words, result.Stems, result.BPM, progress)
		result.Key.Tonic = TransposeKey(result.Key.Tonic, shift)
	}
	progress(95, "Finalizing...")
	return result, nil
}

// stemPlan resolves the payload's stem mode. An empty or unknown mode is
// treated as mix (the cheap side; including tasks queued before the
// feature). For focus it returns the instrument's Suno stemName.
func stemPlan(payload *model.RenderJobPayload) (model.StemMode, string, error) {
	switch payload.StemMode {
	case model.StemModeStems:
		return model.StemModeStems, "", nil
	case model.StemModeFocus:
		if payload.FocusInstrument == nil {
			return "", "", errors.New("focus mode requires an instrument")
		}
		name, ok := client.SunoStemName(*payload.FocusInstrument)
		if !ok {
			return "", "", fmt.Errorf("instrument cannot be separated: %s", *payload.FocusInstrument)
		}
		return model.StemModeFocus, name, nil
	default:
		return model.StemModeMix, "", nil
	}
}

// processWithMock handles rendering with mock data for development
func (w *RenderWorker) processWithMock(ctx context.Context, jobID string, op credit.Operation, payload *model.RenderJobPayload) error {
	steps := []struct {
		progress int
		step     string
		duration time.Duration
	}{
		{10, "Analyzing song structure...", 2 * time.Second},
		{20, "Generating drums track...", 3 * time.Second},
		{35, "Generating bass track...", 3 * time.Second},
		{50, "Generating piano track...", 3 * time.Second},
		{65, "Generating guitar track...", 3 * time.Second},
		{80, "Generating synth track...", 3 * time.Second},
		{90, "Mixing stems...", 2 * time.Second},
		{95, "Finalizing...", 1 * time.Second},
	}

	claimed, claimStatus, err := w.renderService.ClaimRun(ctx, jobID)
	if err != nil {
		w.failFinal(ctx, jobID, op, "Render failed", err)
		return fmt.Errorf("could not claim the job: %w", err)
	}
	if !claimed {
		if claimStatus == model.JobStatusCanceled {
			log.Printf("Job %s was canceled before it started; skipping (mock)", jobID)
			w.refundRender(ctx, op, jobID)
		} else {
			log.Printf("Job %s is already %s; skipping (mock)", jobID, claimStatus)
		}
		return nil
	}

	for _, step := range steps {
		select {
		case <-ctx.Done():
			log.Printf("Render job %s cancelled", jobID)
			err := ctx.Err()
			w.failFinal(ctx, jobID, op, "Render failed", err)
			return err
		default:
		}

		w.updateProgress(ctx, jobID, step.progress, step.step)
		select {
		case <-ctx.Done():
			log.Printf("Render job %s cancelled", jobID)
			err := ctx.Err()
			w.failFinal(ctx, jobID, op, "Render failed", err)
			return err
		case <-time.After(step.duration):
		}
	}

	result, err := w.generateMockResult(payload)
	if err != nil {
		err = fmt.Errorf("mock result: %w: %w", err, asynq.SkipRetry)
		w.failFinal(ctx, jobID, op, "Invalid job owner or project", err)
		return err
	}

	if err := w.renderService.CompleteJob(ctx, jobID, result); err != nil {
		w.failFinal(ctx, jobID, op, "Failed to save result", err)
		return err
	}

	resp, err := w.renderService.BuildResult(ctx, result)
	if err != nil {
		log.Printf("Job %s: could not generate the stem URL: %v", jobID, err)
		w.failFinal(ctx, jobID, op, "Could not generate the stem URL", err)
		return err
	}
	w.hub.BroadcastComplete(jobID, resp)
	log.Printf("Render job %s completed (mock)", jobID)
	return nil
}

// uploadStems downloads the Suno stems and writes them to R2. The record
// stores the KEY, not a signed URL; the URL is generated fresh at read time
// (RenderService.GetResult). The job owner is checked before every upload:
// if the account was deleted while the job ran (or the check fails), no
// file is written. The caller wraps the error with SkipRetry like the paid
// path; Suno is not charged again.
func (w *RenderWorker) uploadStems(ctx context.Context, ownerID, projectID string, stems []client.Stem, duration float64) ([]model.StemResultRecord, error) {
	results := make([]model.StemResultRecord, 0, len(stems))
	for _, stem := range stems {
		stemID := uuid.New().String()
		key, err := client.UserKey("stems", ownerID, projectID, stemID+".mp3")
		if err != nil {
			return nil, err
		}
		if err := ownerCanWrite(ctx, w.deletionChecker, ownerID); err != nil {
			return nil, err
		}
		if err := w.transferStem(ctx, stem.URL, key); err != nil {
			return nil, fmt.Errorf("could not transfer the %s stem: %w", stem.Instrument, err)
		}
		results = append(results, model.StemResultRecord{
			ID:           stemID,
			Instrument:   stem.Instrument,
			FileKey:      key,
			Duration:     duration,
			WaveformData: generateWaveform(100),
		})
	}
	return results, nil
}

// transferStem downloads the URL and uploads it to the key. The body is
// read into memory: S3 PutObject needs a content length and a file over the
// cap must not be uploaded halfway.
func (w *RenderWorker) transferStem(ctx context.Context, rawURL, key string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	resp, err := w.downloader.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxStemSize+1))
	if err != nil {
		return err
	}
	if len(data) > maxStemSize {
		return fmt.Errorf("stem exceeds the %d byte cap", maxStemSize)
	}
	_, _, err = w.r2Client.Upload(ctx, key, bytes.NewReader(data), "audio/mpeg")
	return err
}

func (w *RenderWorker) generateResult(payload *model.RenderJobPayload, mode model.StemMode, duration float64, stems []model.StemResultRecord) *model.RenderResultRecord {
	tonic := model.TonicC
	scale := model.ScaleMajor
	if payload.Brief.Key.Tonic != nil {
		tonic = *payload.Brief.Key.Tonic
	}
	if payload.Brief.Key.Scale != nil {
		scale = *payload.Brief.Key.Scale
	}

	bpm := 120
	if payload.Brief.BPM.Value != nil {
		bpm = *payload.Brief.BPM.Value
	}

	return &model.RenderResultRecord{
		ID:        uuid.New().String(),
		BPM:       bpm,
		Duration:  duration,
		Key:       model.KeyResult{Tonic: tonic, Scale: scale},
		StemMode:  mode,
		CreatedAt: time.Now(),
		Stems:     stems,
	}
}

func (w *RenderWorker) updateProgress(ctx context.Context, jobID string, progress int, step string) {
	if err := w.renderService.UpdateJobProgress(ctx, jobID, progress, step); err != nil {
		log.Printf("Failed to update progress: %v", err)
	}
	w.hub.BroadcastProgress(jobID, progress, model.JobStatusRunning, step)
}

func (w *RenderWorker) failJob(ctx context.Context, jobID, errMsg string) {
	if err := w.renderService.FailJob(ctx, jobID, errMsg); err != nil {
		log.Printf("Failed to mark job as failed: %v", err)
	}
	w.hub.BroadcastError(jobID, "RENDER_FAILED", errMsg)
}

// failFinal ends a failed attempt. Only the job's FINAL failure (SkipRetry,
// or asynq's last attempt) writes the failed status and refunds; an
// intermediate failure leaves the job as it is, so a later retry that
// succeeds is not a free render and a visible "failed" always comes with its
// refund (6-G16).
func (w *RenderWorker) failFinal(ctx context.Context, jobID string, op credit.Operation, errMsg string, err error) {
	if !errors.Is(err, asynq.SkipRetry) && !w.lastAttempt(ctx) {
		log.Printf("Job %s: attempt failed, will retry: %v", jobID, err)
		return
	}
	// Detached: the final failure must be written even when ctx is the
	// reason for it (shutdown, deadline).
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	w.failJob(fctx, jobID, errMsg)
	w.refundRender(ctx, op, jobID)
}

// refundRender refunds the render debit.
func (w *RenderWorker) refundRender(ctx context.Context, op credit.Operation, jobID string) {
	w.refund(ctx, op, jobID)
}

func (w *RenderWorker) clock() time.Time {
	if w.now != nil {
		return w.now()
	}
	return time.Now()
}

func (w *RenderWorker) lastAttempt(ctx context.Context) bool {
	if w.isLastAttempt == nil {
		return asynqIsLastAttempt(ctx)
	}
	return w.isLastAttempt(ctx)
}

// refund reverses the render debit on a detached context, so a shutting-down
// worker still refunds. A failure is logged, never returned: returning it
// would retry the whole render for a bookkeeping error.
func (w *RenderWorker) refund(ctx context.Context, op credit.Operation, jobID string) {
	if w.credits == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := w.credits.Refund(rctx, op, jobID); err != nil {
		log.Printf("Job %s: could not refund %s: %v", jobID, op, err)
	}
}

func (w *RenderWorker) generateMockResult(payload *model.RenderJobPayload) (*model.RenderResultRecord, error) {
	bpm := 120
	if payload.Brief.BPM.Value != nil {
		bpm = *payload.Brief.BPM.Value
	}
	duration := estimateDuration(payload)

	tonic := model.TonicC
	scale := model.ScaleMajor
	if payload.Brief.Key.Tonic != nil {
		tonic = *payload.Brief.Key.Tonic
	}
	if payload.Brief.Key.Scale != nil {
		scale = *payload.Brief.Key.Scale
	}

	mode, _, err := stemPlan(payload)
	if err != nil {
		return nil, err
	}
	var instruments []model.Instrument
	switch mode {
	case model.StemModeMix:
		instruments = []model.Instrument{model.InstrumentMix}
	case model.StemModeFocus:
		instruments = []model.Instrument{*payload.FocusInstrument, model.InstrumentRest}
	default:
		instruments = payload.Arrangement.Instruments
	}

	var stems []model.StemResultRecord
	if payload.Vocal != nil {
		// The mock has no sung take; the mock mix file stands in for it.
		vocalID := uuid.New().String()
		key, err := client.UserKey("guides", payload.OwnerID, payload.ProjectID, vocalID+".mp3")
		if err != nil {
			return nil, err
		}
		stems = append(stems, model.StemResultRecord{
			ID:           vocalID,
			Instrument:   model.InstrumentVocal,
			FileKey:      key,
			Duration:     duration,
			WaveformData: generateWaveform(100),
		})
	}
	for _, instrument := range instruments {
		stemID := uuid.New().String()
		key, err := client.UserKey("stems", payload.OwnerID, payload.ProjectID, string(instrument)+".wav")
		if err != nil {
			return nil, err
		}
		stems = append(stems, model.StemResultRecord{
			ID:           stemID,
			Instrument:   instrument,
			FileKey:      key,
			Duration:     duration,
			WaveformData: generateWaveform(100),
		})
	}

	return &model.RenderResultRecord{
		ID:        uuid.New().String(),
		BPM:       bpm,
		Duration:  duration,
		Key:       model.KeyResult{Tonic: tonic, Scale: scale},
		StemMode:  mode,
		CreatedAt: time.Now(),
		Stems:     stems,
	}, nil
}

// estimateDuration estimates seconds as total bars x 4 beats / BPM x 60.
func estimateDuration(payload *model.RenderJobPayload) float64 {
	var totalBars int
	for _, section := range payload.Brief.Structure {
		totalBars += section.Bars
	}
	bpm := 120
	if payload.Brief.BPM.Value != nil {
		bpm = *payload.Brief.BPM.Value
	}
	return float64(totalBars*4) / float64(bpm) * 60
}

func generateWaveform(points int) []float64 {
	waveform := make([]float64, points)
	for i := range waveform {
		waveform[i] = 0.1 + float64(i%10)/15.0
	}
	return waveform
}
