package worker

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/hibiken/asynq"
	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/config"
	"github.com/makeasinger/api/internal/credit"
	"github.com/makeasinger/api/internal/jobs"
	"github.com/makeasinger/api/internal/model"
	"github.com/makeasinger/api/internal/service"
	"github.com/makeasinger/api/internal/websocket"
)

type altSetup struct {
	w    *RenderWorker
	svc  *service.RenderService
	fake *credit.FakeSpender
	suno *vocalSuno
	guid *fakeGuideAudio
	repo *jobs.MemoryStore
	d    *fakeStorage
}

func newAltSetup(t *testing.T, status model.JobStatus) *altSetup {
	t.Helper()
	s, guid, d, w := vocalSetup(t)
	srv := audioServer(t)
	s.trackByID = &client.Track{ID: "a2", AudioURL: srv.URL + "/tam2.mp3", Duration: 120}
	repo := jobs.NewMemoryStore(nil)
	putJob(t, repo, status)
	svc := service.NewRenderService(repo, nil, d, &config.R2Config{})
	fake := &credit.FakeSpender{IsEnforced: true}
	w.renderService, w.hub, w.r2Client = svc, websocket.NewHub(nil), d
	w.WithCredits(fake)
	w.isLastAttempt = func(context.Context) bool { return false }
	return &altSetup{w: w, svc: svc, fake: fake, suno: s, guid: guid, repo: repo, d: d}
}

func altTask(t *testing.T, mod func(p *model.RenderJobPayload)) *asynq.Task {
	t.Helper()
	p := vocalPayload()
	p.Alternate = &model.AlternateSource{SourceJobID: "6f1c2a10-0000-4000-8000-0000000000b1", TaskID: "t1", AudioID: "a2"}
	if mod != nil {
		mod(p)
	}
	pb, _ := json.Marshal(p)
	data, _ := json.Marshal(map[string]any{"jobId": testJobID, "payload": json.RawMessage(pb)})
	return asynq.NewTask(service.TaskTypeRender, data)
}

func TestAlternate_NoGenerateCall(t *testing.T) {
	a := newAltSetup(t, model.JobStatusQueued)
	if err := a.w.ProcessTask(context.Background(), altTask(t, nil)); err != nil {
		t.Fatalf("ProcessTask: %v", err)
	}
	if a.suno.generateCalls != 0 || slices.Contains(a.suno.calls, "GenerateMusic") || slices.Contains(a.suno.calls, "WaitMusic") {
		t.Errorf("a new generation was made: %v", a.suno.calls)
	}
	count := func(name string) int {
		n := 0
		for _, c := range a.suno.calls {
			if c == name {
				n++
			}
		}
		return n
	}
	if count("SeparateVocal") != 1 || count("TimestampedLyrics") != 1 || count("TrackByID") != 1 {
		t.Errorf("calls = %v", a.suno.calls)
	}
	if a.suno.separateArgs != [2]string{"t1", "a2"} || a.suno.wordsArgs != [2]string{"t1", "a2"} || a.suno.trackByIDArgs != [2]string{"t1", "a2"} {
		t.Errorf("args: separate %v words %v track %v", a.suno.separateArgs, a.suno.wordsArgs, a.suno.trackByIDArgs)
	}
	if st := jobStatus(t, a.svc); st != model.JobStatusSucceeded {
		t.Fatalf("status = %s", st)
	}
	job, _ := a.repo.Get(context.Background(), testJobID)
	var res model.RenderResultRecord
	if err := json.Unmarshal(job.Result, &res); err != nil {
		t.Fatal(err)
	}
	if got := instruments(res.Stems); !slices.Equal(got, []model.Instrument{model.InstrumentVocal, model.InstrumentMix}) {
		t.Errorf("stems = %v, want [vocal mix]", got)
	}
	if res.Duration != 120 {
		t.Errorf("duration = %v, want the second track's 120", res.Duration)
	}
	if len(res.LyricTimeline) != 1 || res.Alternate != nil {
		t.Errorf("timeline %+v alternate %+v", res.LyricTimeline, res.Alternate)
	}
	if len(a.fake.Refunds) != 0 {
		t.Errorf("refunds = %+v", a.fake.Refunds)
	}
}

func TestAlternate_TrackMissingRefunds(t *testing.T) {
	a := newAltSetup(t, model.JobStatusQueued)
	a.suno.trackByIDErr = client.ErrTrackMissing
	err := a.w.ProcessTask(context.Background(), altTask(t, nil))
	if !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("err = %v, want SkipRetry", err)
	}
	if st := jobStatus(t, a.svc); st != model.JobStatusFailed {
		t.Errorf("status = %s, want failed", st)
	}
	if got := renderRefunds(a.fake); len(got) != 1 || got[0].ID != testJobID || got[0].Op != credit.OpRenderAlternate {
		t.Errorf("refunds = %+v", got)
	}
	if slices.Contains(a.suno.calls, "SeparateVocal") {
		t.Errorf("separation was called: %v", a.suno.calls)
	}
}

func TestAlternate_TrackReadErrorIsRetryable(t *testing.T) {
	a := newAltSetup(t, model.JobStatusQueued)
	a.suno.trackByIDErr = errors.New("suno 503")
	err := a.w.ProcessTask(context.Background(), altTask(t, nil))
	if err == nil || errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("err = %v, want a retryable error", err)
	}
	if st := jobStatus(t, a.svc); st == model.JobStatusFailed {
		t.Error("an intermediate failure marked the job failed")
	}
	if len(renderRefunds(a.fake)) != 0 || slices.Contains(a.suno.calls, "SeparateVocal") {
		t.Errorf("refunds %+v calls %v", a.fake.Refunds, a.suno.calls)
	}
}

func TestAlternate_SeparationFailsRefunds(t *testing.T) {
	a := newAltSetup(t, model.JobStatusQueued)
	a.suno.separated = nil
	a.suno.separateErr = errors.New("separation failed")
	err := a.w.ProcessTask(context.Background(), altTask(t, nil))
	if !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("err = %v, want SkipRetry", err)
	}
	if st := jobStatus(t, a.svc); st != model.JobStatusFailed {
		t.Errorf("status = %s", st)
	}
	if got := renderRefunds(a.fake); len(got) != 1 || got[0].Op != credit.OpRenderAlternate {
		t.Errorf("refunds = %+v", got)
	}
}

func TestAlternate_PlusGetsGuide(t *testing.T) {
	a := newAltSetup(t, model.JobStatusQueued)
	if err := a.w.ProcessTask(context.Background(), altTask(t, func(p *model.RenderJobPayload) { p.GuideAnalysis = true })); err != nil {
		t.Fatalf("ProcessTask: %v", err)
	}
	if a.guid.analyzeCalls != 1 {
		t.Errorf("analyze calls = %d, want 1", a.guid.analyzeCalls)
	}
	job, _ := a.repo.Get(context.Background(), testJobID)
	var res model.RenderResultRecord
	_ = json.Unmarshal(job.Result, &res)
	if res.Guide == nil || res.Guide.NotesKey == nil {
		t.Errorf("guide = %+v, want the note strip", res.Guide)
	}
}

func TestAlternate_CanceledBeforeClaim(t *testing.T) {
	a := newAltSetup(t, model.JobStatusQueued)
	// The cancel commits in the gap between the status check and the claim.
	a.w.afterStatusCheck = func() {
		if _, err := a.svc.CancelRender(context.Background(), "kullanici-a", testJobID); err != nil {
			t.Error(err)
		}
	}
	if err := a.w.ProcessTask(context.Background(), altTask(t, nil)); err != nil {
		t.Fatalf("ProcessTask: %v", err)
	}
	if len(a.suno.calls) != 0 {
		t.Errorf("Suno was called: %v", a.suno.calls)
	}
	if got := renderRefunds(a.fake); len(got) == 0 || got[0].ID != testJobID {
		t.Errorf("refunds = %+v, want the cancel's refund", got)
	}
}

func TestAlternate_AlreadyCanceledSkipsSuno(t *testing.T) {
	a := newAltSetup(t, model.JobStatusCanceled)
	if err := a.w.ProcessTask(context.Background(), altTask(t, nil)); err != nil {
		t.Fatal(err)
	}
	if len(a.suno.calls) != 0 {
		t.Errorf("Suno was called: %v", a.suno.calls)
	}
	if got := renderRefunds(a.fake); len(got) != 1 || got[0].Op != credit.OpRenderAlternate {
		t.Errorf("refunds = %+v", got)
	}
}

type deletedOwner struct{}

func (deletedOwner) IsDeleted(context.Context, string) (bool, error) { return true, nil }

func TestAlternate_DeletedOwner(t *testing.T) {
	a := newAltSetup(t, model.JobStatusQueued)
	a.w.deletionChecker = deletedOwner{}
	err := a.w.ProcessTask(context.Background(), altTask(t, nil))
	if !errors.Is(err, asynq.SkipRetry) {
		t.Fatalf("err = %v, want SkipRetry", err)
	}
	if len(a.suno.calls) != 0 {
		t.Errorf("Suno was called: %v", a.suno.calls)
	}
	if got := renderRefunds(a.fake); len(got) != 1 {
		t.Errorf("refunds = %+v", got)
	}
}
