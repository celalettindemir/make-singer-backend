package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/makeasinger/api/internal/credit"
	"github.com/makeasinger/api/internal/jobs"
	"github.com/makeasinger/api/internal/model"
)

// AlternateCosts are the prices a quote shows: the alternate price while the
// offer stands, the normal mix price otherwise. The debit itself uses the
// credit service's own price table.
type AlternateCosts struct {
	Mix       int
	Alternate int
}

// ErrAlternateUnavailable: the first extra version is not offered (R-REN-11).
// Reason is one of model.AlternateReason*; Cost is the price of a normal
// render. Nothing was spent.
type ErrAlternateUnavailable struct {
	Reason string
	Cost   int
}

func (e ErrAlternateUnavailable) Error() string {
	return "the first extra version is not available: " + e.Reason
}

// WithAlternate configures the first extra version: the kill switch, how
// long after the generation it is offered and the prices a quote shows.
// Without it the offer is off.
func (s *RenderService) WithAlternate(enabled bool, window time.Duration, costs AlternateCosts) *RenderService {
	s.altEnabled, s.altWindow, s.altCosts = enabled, window, costs
	return s
}

func (s *RenderService) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// alternateReason decides whether the offer of a stored result stands. ""
// means available. It is the single rule behind both the quote and the start.
func (s *RenderService) alternateReason(rec *model.RenderResultRecord, payload *model.RenderJobPayload, lyricsHash string) string {
	switch {
	case !s.altEnabled:
		return model.AlternateReasonDisabled
	case rec.Alternate == nil || payload.Hum != nil || payload.Alternate != nil:
		return model.AlternateReasonNone
	case rec.Alternate.ClaimedBy != "":
		return model.AlternateReasonUsed
	case s.clock().After(rec.Alternate.GeneratedAt.Add(s.altWindow)):
		return model.AlternateReasonExpired
	case lyricsHash != model.LyricsHash(payload.Vocal.Sections):
		return model.AlternateReasonLyricsChanged
	}
	return ""
}

// alternateSource loads the caller's source job. Anything that is not the
// caller's own succeeded mix render with a vocal is ErrJobNotFound.
func (s *RenderService) alternateSource(ctx context.Context, userID, jobID string) (*model.Job, error) {
	job, err := s.repo.GetOwned(ctx, userID, jobID)
	if err != nil {
		return nil, err
	}
	return job, checkAlternateSource(job)
}

func checkAlternateSource(job *model.Job) error {
	if job.Type != model.JobTypeRender || job.Status != model.JobStatusSucceeded {
		return ErrJobNotFound
	}
	_, _, err := decodeAlternateSource(job)
	return err
}

// decodeAlternateSource reads the payload and result of a source job.
func decodeAlternateSource(job *model.Job) (*model.RenderJobPayload, *model.RenderResultRecord, error) {
	var payload model.RenderJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return nil, nil, fmt.Errorf("could not read the render payload: %w", err)
	}
	if payload.Vocal == nil || (payload.StemMode != "" && payload.StemMode != model.StemModeMix) {
		return nil, nil, ErrJobNotFound
	}
	var rec model.RenderResultRecord
	if err := json.Unmarshal(job.Result, &rec); err != nil {
		return nil, nil, fmt.Errorf("could not read the render result: %w", err)
	}
	return &payload, &rec, nil
}

// QuoteAlternate says whether the first extra version of a render is
// offered. It spends nothing.
func (s *RenderService) QuoteAlternate(ctx context.Context, userID, sourceJobID, lyricsHash string) (*model.RenderAlternateQuote, error) {
	job, err := s.alternateSource(ctx, userID, sourceJobID)
	if err != nil {
		return nil, err
	}
	payload, rec, err := decodeAlternateSource(job)
	if err != nil {
		return nil, err
	}
	if reason := s.alternateReason(rec, payload, lyricsHash); reason != "" {
		return &model.RenderAlternateQuote{Cost: s.altCosts.Mix, Reason: &reason}, nil
	}
	until := rec.Alternate.GeneratedAt.Add(s.altWindow).UTC().Truncate(time.Second)
	return &model.RenderAlternateQuote{Available: true, Cost: s.altCosts.Alternate, AvailableUntil: &until}, nil
}

// StartAlternate starts the first extra version: it takes the claim on the
// source job's second track, debits the alternate price, then queues a job
// that separates that track (no new generation). Every failure after the
// claim gives the track back; every failure after the debit refunds it.
func (s *RenderService) StartAlternate(ctx context.Context, userID, sourceJobID string, req *model.RenderAlternateRequest) (*model.RenderStartResponse, error) {
	job, err := s.alternateSource(ctx, userID, sourceJobID)
	if err != nil {
		return nil, err
	}
	payload, rec, err := decodeAlternateSource(job)
	if err != nil {
		return nil, err
	}
	if reason := s.alternateReason(rec, payload, req.LyricsHash); reason != "" {
		return nil, ErrAlternateUnavailable{Reason: reason, Cost: s.altCosts.Mix}
	}

	jobID := uuid.New().String()
	// The claim is the only authority: it re-decides on the locked row, so
	// of two concurrent starts exactly one gets the track.
	var taken model.AlternateTrackRecord
	if err := s.repo.Update(ctx, sourceJobID, func(j *model.Job) error {
		if !j.IsOwnedBy(userID) {
			return ErrJobNotFound
		}
		if err := checkAlternateSource(j); err != nil {
			return err
		}
		p, r, err := decodeAlternateSource(j)
		if err != nil {
			return err
		}
		if reason := s.alternateReason(r, p, req.LyricsHash); reason != "" {
			return ErrAlternateUnavailable{Reason: reason, Cost: s.altCosts.Mix}
		}
		r.Alternate.ClaimedBy = jobID
		taken = *r.Alternate
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		j.Result = b
		return nil
	}); err != nil {
		return nil, err
	}

	op := credit.OpRenderAlternate
	release := func() { s.releaseAlternate(ctx, sourceJobID, jobID) }

	newPayload := *payload
	newPayload.Alternate = &model.AlternateSource{SourceJobID: sourceJobID, TaskID: taken.TaskID, AudioID: taken.AudioID}
	// The note strip is a Plus right, decided again from the current plan.
	newPayload.GuideAnalysis = s.guideAnalysis(ctx, userID)
	payloadBytes, err := json.Marshal(&newPayload)
	if err != nil {
		release()
		return nil, fmt.Errorf("failed to marshal payload: %w", err)
	}

	balance := 0
	if s.credits != nil {
		balance, err = s.credits.Spend(ctx, userID, op, jobID, payload.ProjectID)
		if err != nil {
			var insufficient *credit.InsufficientError
			if errors.As(err, &insufficient) || s.credits.Enforced() {
				release()
				return nil, err
			}
			// Shadow mode: nothing is debited, so a failed balance read
			// must not fail the render.
			log.Printf("Job %s: shadow credit read failed: %v", jobID, err)
			balance = 0
		}
	}
	fail := func(err error) (*model.RenderStartResponse, error) {
		s.refundJob(ctx, op, jobID)
		release()
		return nil, err
	}

	now := s.clock()
	newJob := &model.Job{
		ID: jobID, Type: model.JobTypeRender, OwnerID: userID, Status: model.JobStatusQueued, CreatedAt: now,
		ProjectID: payload.ProjectID, ProjectName: req.ProjectName, Payload: payloadBytes,
	}
	if err := s.repo.Create(ctx, newJob); err != nil {
		return fail(fmt.Errorf("failed to save job: %w", err))
	}
	task, err := newRenderTask(jobID, payloadBytes)
	if err != nil {
		return fail(fmt.Errorf("failed to create task: %w", err))
	}
	if _, err := s.asynqClient.Enqueue(task, asynq.Queue("render"), asynq.MaxRetry(3), asynq.Retention(24*time.Hour)); err != nil {
		// The job record exists; it is canceled so it never shows as live.
		_ = s.repo.Update(context.WithoutCancel(ctx), jobID, func(j *model.Job) error {
			j.Status = model.JobStatusCanceled
			t := time.Now()
			j.CompletedAt = &t
			return nil
		})
		return fail(fmt.Errorf("failed to enqueue task: %w", err))
	}
	return &model.RenderStartResponse{
		JobID: jobID, Status: model.JobStatusQueued, EstimatedDuration: 45, CreatedAt: now, Balance: balance,
	}, nil
}

// releaseAlternate gives the second track back, but only while the claim is
// still the given job's. Detached from the request so a canceled request
// cannot leave the track locked; a failure is logged (the offer then stays
// used, which is the safe side).
func (s *RenderService) releaseAlternate(ctx context.Context, sourceJobID, claimedBy string) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err := s.repo.Update(rctx, sourceJobID, func(j *model.Job) error {
		var rec model.RenderResultRecord
		if err := json.Unmarshal(j.Result, &rec); err != nil {
			return err
		}
		if rec.Alternate == nil || rec.Alternate.ClaimedBy != claimedBy {
			return jobs.ErrSkipWrite
		}
		rec.Alternate.ClaimedBy = ""
		b, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		j.Result = b
		return nil
	})
	if err != nil && !errors.Is(err, jobs.ErrSkipWrite) {
		log.Printf("Job %s: could not release the alternate claim of %s: %v", claimedBy, sourceJobID, err)
	}
}

// guideAnalysis reports whether the user's plan includes the note strip. A
// plan read failure means no analysis, never a refusal.
func (s *RenderService) guideAnalysis(ctx context.Context, userID string) bool {
	if s.credits == nil {
		return false
	}
	plus, err := s.credits.HasPlan(ctx, userID, credit.TierPlus)
	if err != nil {
		log.Printf("User %s: could not check the plan, no note analysis: %v", userID, err)
		return false
	}
	return plus
}
