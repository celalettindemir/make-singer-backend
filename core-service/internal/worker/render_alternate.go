package worker

import (
	"context"
	"errors"
	"fmt"

	"github.com/hibiken/asynq"
	"github.com/makeasinger/api/internal/client"
	"github.com/makeasinger/api/internal/model"
)

// generateAlternate is the first extra version: no new generation, the
// second track of the source job is separated and timed like a normal mix +
// vocal render. The claim and the deletion check come before the first Suno
// call (the track read is a free read; the separation is the first paid
// call). A track that is gone fails for good (SkipRetry, refund); a failed
// track read is retryable, nothing is spent yet.
func (w *RenderWorker) generateAlternate(ctx context.Context, payload *model.RenderJobPayload, progress func(int, string), claim func() (bool, error)) (*model.RenderResultRecord, error) {
	src := payload.Alternate
	if w.r2Client == nil {
		return nil, fmt.Errorf("storage is not configured, Suno was not called: %w", asynq.SkipRetry)
	}
	if _, err := client.UserKey("stems", payload.OwnerID, payload.ProjectID, "x.mp3"); err != nil {
		return nil, fmt.Errorf("job owner/project does not fit the key, Suno was not called: %w: %w", err, asynq.SkipRetry)
	}
	mode, _, err := stemPlan(payload)
	if err != nil || mode != model.StemModeMix || payload.Vocal == nil || payload.Hum != nil || src.TaskID == "" || src.AudioID == "" {
		return nil, fmt.Errorf("the alternate payload is not a mix render with a vocal, Suno was not called: %w", asynq.SkipRetry)
	}
	vs, err := w.vocalSeparator(payload)
	if err != nil {
		return nil, fmt.Errorf("vocal render unavailable, Suno was not called: %w: %w", err, asynq.SkipRetry)
	}
	reader, ok := w.music.(client.TrackReader)
	if !ok || vs == nil {
		return nil, fmt.Errorf("the alternate render is not configured, Suno was not called: %w", asynq.SkipRetry)
	}
	if err := ownerCanWrite(ctx, w.deletionChecker, payload.OwnerID); err != nil {
		if errors.Is(err, errOwnerDeleted) {
			return nil, fmt.Errorf("suno was not called: %w: %w", err, asynq.SkipRetry)
		}
		return nil, fmt.Errorf("suno was not called: %w", err)
	}

	progress(5, "Finding the second version...")
	claimed, err := claim()
	if err != nil {
		return nil, fmt.Errorf("could not claim the job, suno was not called: %w", err)
	}
	if !claimed {
		return nil, errJobCanceled
	}

	track, err := reader.TrackByID(ctx, src.TaskID, src.AudioID)
	if err != nil {
		if errors.Is(err, client.ErrTrackMissing) {
			return nil, fmt.Errorf("the second track is gone: %w: %w", err, asynq.SkipRetry)
		}
		return nil, fmt.Errorf("could not read the second track: %w", err)
	}
	if track.AudioURL == "" {
		return nil, fmt.Errorf("the second track has no URL: %w", asynq.SkipRetry)
	}
	return w.generateFromTrack(ctx, payload, src.TaskID, track, progress)
}
