package service

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/makeasinger/api/internal/credit"
	"github.com/makeasinger/api/internal/jobs"
	"github.com/makeasinger/api/internal/model"
)

const altUser = "kullanici-a"

var altGenerated = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

func altSections() []model.GuideSection {
	return []model.GuideSection{
		{ID: "verse-0", Type: "verse", Lines: []string{"Merhaba", "dünya"}},
		{ID: "chorus-1", Type: "chorus", Lines: []string{}},
	}
}

type altEnv struct {
	repo *jobs.MemoryStore
	fake *credit.FakeSpender
	svc  *RenderService
	now  time.Time
	hash string
}

type altOpts struct {
	noAlternate bool
	claimedBy   string
	owner       string
	status      model.JobStatus
	mutate      func(p *model.RenderJobPayload)
}

func newAltEnv(t *testing.T, o altOpts) *altEnv {
	t.Helper()
	liveRedis(t)
	e := &altEnv{repo: jobs.NewMemoryStore(nil), fake: &credit.FakeSpender{Bal: 100}, now: altGenerated.Add(time.Hour)}
	e.svc = NewRenderService(e.repo, creditAsynqClient(t), nil, testR2Cfg()).WithCredits(e.fake).
		WithAlternate(true, 312*time.Hour, AlternateCosts{Mix: 23, Alternate: 10})
	e.svc.now = func() time.Time { return e.now }
	e.hash = model.LyricsHash(altSections())

	payload := &model.RenderJobPayload{
		OwnerID: altUser, ProjectID: "p1", StemMode: model.StemModeMix, GuideAnalysis: true,
		Vocal: &model.VocalRequest{Voice: model.VoiceFemale, Title: "T", Sections: altSections(), Range: &model.VocalRange{Low: 50, High: 70}},
	}
	if o.mutate != nil {
		o.mutate(payload)
	}
	pb, _ := json.Marshal(payload)
	rec := &model.RenderResultRecord{ID: "r1", StemMode: model.StemModeMix, Stems: []model.StemResultRecord{{ID: "s", FileKey: "k"}}}
	if !o.noAlternate {
		rec.Alternate = &model.AlternateTrackRecord{TaskID: "t1", AudioID: "a2", GeneratedAt: altGenerated, ClaimedBy: o.claimedBy}
	}
	rb, _ := json.Marshal(rec)
	owner := altUser
	if o.owner != "" {
		owner = o.owner
	}
	status := model.JobStatusSucceeded
	if o.status != "" {
		status = o.status
	}
	job := &model.Job{ID: testJobID, Type: model.JobTypeRender, OwnerID: owner, Status: model.JobStatusQueued, ProjectID: "p1", Payload: pb}
	if err := e.repo.Create(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if err := e.repo.Update(context.Background(), testJobID, func(j *model.Job) error {
		j.Status, j.Result = status, rb
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *altEnv) source(t *testing.T) model.RenderResultRecord {
	t.Helper()
	j, err := e.repo.Get(context.Background(), testJobID)
	if err != nil {
		t.Fatal(err)
	}
	var rec model.RenderResultRecord
	if err := json.Unmarshal(j.Result, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func (e *altEnv) quote(t *testing.T, hash string) *model.RenderAlternateQuote {
	t.Helper()
	q, err := e.svc.QuoteAlternate(context.Background(), altUser, testJobID, hash)
	if err != nil {
		t.Fatalf("QuoteAlternate: %v", err)
	}
	return q
}

func reasonOf(q *model.RenderAlternateQuote) string {
	if q.Reason == nil {
		return "<nil>"
	}
	return *q.Reason
}

func TestQuoteAlternate_Unused(t *testing.T) {
	e := newAltEnv(t, altOpts{})
	q := e.quote(t, e.hash)
	until := altGenerated.Add(312 * time.Hour)
	if !q.Available || q.Cost != 10 || q.Reason != nil || q.AvailableUntil == nil || !q.AvailableUntil.Equal(until) {
		t.Errorf("quote = %+v until %v", q, q.AvailableUntil)
	}
	b, _ := json.Marshal(q)
	if string(b) != `{"available":true,"cost":10,"availableUntil":"2026-12-31T10:00:00Z","reason":null}` {
		t.Errorf("json = %s", b)
	}
	if len(e.fake.Spends) != 0 {
		t.Errorf("a quote must spend nothing: %+v", e.fake.Spends)
	}
}

func TestQuoteAlternate_Refused(t *testing.T) {
	cases := []struct {
		name   string
		o      altOpts
		hash   string
		mod    func(e *altEnv)
		reason string
	}{
		{name: "used", o: altOpts{claimedBy: "j9"}, reason: "used"},
		{name: "expired", mod: func(e *altEnv) { e.now = altGenerated.Add(312*time.Hour + time.Second) }, reason: "expired"},
		{name: "lyrics_changed", hash: "0000000000000000000000000000000000000000000000000000000000000000", reason: "lyrics_changed"},
		{name: "old record", o: altOpts{noAlternate: true}, reason: "none"},
		{name: "disabled", mod: func(e *altEnv) { e.svc.WithAlternate(false, 312*time.Hour, AlternateCosts{Mix: 23, Alternate: 10}) }, reason: "disabled"},
		{name: "hum job", o: altOpts{mutate: func(p *model.RenderJobPayload) { p.Hum = &model.HumJob{Key: "k"} }}, reason: "none"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newAltEnv(t, c.o)
			if c.mod != nil {
				c.mod(e)
			}
			hash := c.hash
			if hash == "" {
				hash = e.hash
			}
			q := e.quote(t, hash)
			if q.Available || q.Cost != 23 || q.AvailableUntil != nil || reasonOf(q) != c.reason {
				t.Errorf("quote = %+v reason %s", q, reasonOf(q))
			}
			b, _ := json.Marshal(q)
			want := `{"available":false,"cost":23,"availableUntil":null,"reason":"` + c.reason + `"}`
			if string(b) != want {
				t.Errorf("json = %s, want %s", b, want)
			}
			_, err := e.svc.StartAlternate(context.Background(), altUser, testJobID, &model.RenderAlternateRequest{LyricsHash: hash})
			var un ErrAlternateUnavailable
			if !errors.As(err, &un) || un.Reason != c.reason || un.Cost != 23 {
				t.Errorf("StartAlternate err = %v, want unavailable %s/23", err, c.reason)
			}
			if len(e.fake.Spends) != 0 {
				t.Errorf("a refused start must not spend: %+v", e.fake.Spends)
			}
		})
	}
}

func TestQuoteAlternate_NotFound(t *testing.T) {
	cases := map[string]altOpts{
		"foreign owner": {owner: "baska"},
		"not succeeded": {status: model.JobStatusFailed},
		"no vocal":      {mutate: func(p *model.RenderJobPayload) { p.Vocal = nil }},
		"stems mode":    {mutate: func(p *model.RenderJobPayload) { p.StemMode = model.StemModeStems }},
	}
	for name, o := range cases {
		t.Run(name, func(t *testing.T) {
			e := newAltEnv(t, o)
			if _, err := e.svc.QuoteAlternate(context.Background(), altUser, testJobID, e.hash); !errors.Is(err, ErrJobNotFound) {
				t.Errorf("quote err = %v, want ErrJobNotFound", err)
			}
			if _, err := e.svc.StartAlternate(context.Background(), altUser, testJobID, &model.RenderAlternateRequest{LyricsHash: e.hash}); !errors.Is(err, ErrJobNotFound) {
				t.Errorf("start err = %v, want ErrJobNotFound", err)
			}
			if len(e.fake.Spends) != 0 {
				t.Errorf("spends = %+v", e.fake.Spends)
			}
		})
	}
	t.Run("unknown job", func(t *testing.T) {
		e := newAltEnv(t, altOpts{})
		if _, err := e.svc.QuoteAlternate(context.Background(), altUser, testJobID2, e.hash); !errors.Is(err, ErrJobNotFound) {
			t.Errorf("err = %v", err)
		}
	})
}

func TestStartAlternate_ChargesTenAndClaims(t *testing.T) {
	e := newAltEnv(t, altOpts{})
	before, _ := e.repo.EventsAfter(context.Background(), altUser, testJobID, 0, 100)
	resp, err := e.svc.StartAlternate(context.Background(), altUser, testJobID, &model.RenderAlternateRequest{LyricsHash: e.hash, ProjectName: "Gece"})
	if err != nil {
		t.Fatalf("StartAlternate: %v", err)
	}
	if resp.Status != model.JobStatusQueued || resp.Balance != 100 || resp.JobID == "" || resp.EstimatedDuration != 45 {
		t.Errorf("response = %+v", resp)
	}
	if len(e.fake.Spends) != 1 {
		t.Fatalf("spends = %+v", e.fake.Spends)
	}
	sp := e.fake.Spends[0]
	if sp.Op != credit.OpRenderAlternate || sp.ID != resp.JobID || sp.User != altUser || sp.Project != "p1" {
		t.Errorf("spend = %+v", sp)
	}
	if got := e.source(t).Alternate.ClaimedBy; got != resp.JobID {
		t.Errorf("ClaimedBy = %q, want %q", got, resp.JobID)
	}
	after, _ := e.repo.EventsAfter(context.Background(), altUser, testJobID, 0, 100)
	if len(after) != len(before) {
		t.Errorf("source job events %d -> %d, want no new event", len(before), len(after))
	}

	job, err := e.repo.Get(context.Background(), resp.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Type != model.JobTypeRender || job.OwnerID != altUser || job.ProjectID != "p1" || job.ProjectName != "Gece" || job.Status != model.JobStatusQueued {
		t.Errorf("job = %+v", job)
	}
	var src, got model.RenderJobPayload
	srcJob, _ := e.repo.Get(context.Background(), testJobID)
	_ = json.Unmarshal(srcJob.Payload, &src)
	if err := json.Unmarshal(job.Payload, &got); err != nil {
		t.Fatal(err)
	}
	if got.Alternate == nil || *got.Alternate != (model.AlternateSource{SourceJobID: testJobID, TaskID: "t1", AudioID: "a2"}) {
		t.Errorf("alternate source = %+v", got.Alternate)
	}
	got.Alternate, got.GuideAnalysis = nil, src.GuideAnalysis // decided again, see the next test
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(src)
	if string(a) != string(b) {
		t.Errorf("payload differs from the source beyond Alternate:\n%s\n%s", a, b)
	}
	// The next quote says used.
	if q := e.quote(t, e.hash); q.Available || reasonOf(q) != "used" || q.Cost != 23 {
		t.Errorf("quote after start = %+v", q)
	}
}

func TestStartAlternate_GuideAnalysisFromCurrentPlan(t *testing.T) {
	e := newAltEnv(t, altOpts{mutate: func(p *model.RenderJobPayload) { p.GuideAnalysis = true }})
	e.fake.Plus = false // the caller is no longer Plus
	resp, err := e.svc.StartAlternate(context.Background(), altUser, testJobID, &model.RenderAlternateRequest{LyricsHash: e.hash})
	if err != nil {
		t.Fatal(err)
	}
	job, _ := e.repo.Get(context.Background(), resp.JobID)
	var p model.RenderJobPayload
	_ = json.Unmarshal(job.Payload, &p)
	if p.GuideAnalysis {
		t.Error("GuideAnalysis must be decided again from the current plan")
	}
	if p.Vocal == nil || p.Vocal.Range == nil || p.Vocal.Range.Low != 50 {
		t.Errorf("vocal range must come from the source payload: %+v", p.Vocal)
	}
}

func TestStartAlternate_SecondClaimConflicts(t *testing.T) {
	e := newAltEnv(t, altOpts{})
	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, used := 0, 0
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := e.svc.StartAlternate(context.Background(), altUser, testJobID, &model.RenderAlternateRequest{LyricsHash: e.hash})
			mu.Lock()
			defer mu.Unlock()
			var un ErrAlternateUnavailable
			switch {
			case err == nil:
				ok++
			case errors.As(err, &un) && un.Reason == "used" && un.Cost == 23:
				used++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	close(start)
	wg.Wait()
	if ok != 1 || used != n-1 {
		t.Errorf("ok %d, used %d; want 1 and %d", ok, used, n-1)
	}
	if len(e.fake.Spends) != 1 {
		t.Errorf("spends = %d, want exactly one", len(e.fake.Spends))
	}
	if len(e.fake.Refunds) != 0 {
		t.Errorf("refunds = %+v", e.fake.Refunds)
	}
}

func TestStartAlternate_Insufficient(t *testing.T) {
	e := newAltEnv(t, altOpts{})
	e.fake.Insufficient, e.fake.Required, e.fake.Bal = true, 10, 3
	_, err := e.svc.StartAlternate(context.Background(), altUser, testJobID, &model.RenderAlternateRequest{LyricsHash: e.hash})
	var ins *credit.InsufficientError
	if !errors.As(err, &ins) || ins.Required != 10 {
		t.Fatalf("err = %v, want InsufficientError 10", err)
	}
	if got := e.source(t).Alternate.ClaimedBy; got != "" {
		t.Errorf("claim must be released, ClaimedBy = %q", got)
	}
	if jobCount(t, e.repo) != 1 {
		t.Errorf("a job was created")
	}
	// Money back and the offer is still there.
	e.fake.Insufficient = false
	if q := e.quote(t, e.hash); !q.Available {
		t.Errorf("quote = %+v, want available", q)
	}
}

func TestStartAlternate_EnqueueFailureRefundsAndReleases(t *testing.T) {
	e := newAltEnv(t, altOpts{})
	// A closed queue client fails the enqueue after the debit.
	closed := creditAsynqClient(t)
	_ = closed.Close()
	e.svc.asynqClient = closed
	_, err := e.svc.StartAlternate(context.Background(), altUser, testJobID, &model.RenderAlternateRequest{LyricsHash: e.hash})
	if err == nil {
		t.Fatal("want an error")
	}
	if len(e.fake.Spends) != 1 || len(e.fake.Refunds) != 1 || e.fake.Refunds[0].ID != e.fake.Spends[0].ID {
		t.Errorf("spends %+v refunds %+v", e.fake.Spends, e.fake.Refunds)
	}
	if got := e.source(t).Alternate.ClaimedBy; got != "" {
		t.Errorf("claim must be released, ClaimedBy = %q", got)
	}
}

func TestCancelQueuedAlternate_ReleasesClaim(t *testing.T) {
	e := newAltEnv(t, altOpts{})
	resp, err := e.svc.StartAlternate(context.Background(), altUser, testJobID, &model.RenderAlternateRequest{LyricsHash: e.hash})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.CancelRender(context.Background(), altUser, resp.JobID); err != nil {
		t.Fatal(err)
	}
	if len(e.fake.Refunds) != 1 || e.fake.Refunds[0].ID != resp.JobID {
		t.Errorf("refunds = %+v", e.fake.Refunds)
	}
	if got := e.source(t).Alternate.ClaimedBy; got != "" {
		t.Errorf("ClaimedBy = %q, want released", got)
	}
	if q := e.quote(t, e.hash); !q.Available || q.Cost != 10 {
		t.Errorf("quote = %+v, want available again", q)
	}
}

func TestCancelRunningAlternate_KeepsClaim(t *testing.T) {
	e := newAltEnv(t, altOpts{})
	resp, err := e.svc.StartAlternate(context.Background(), altUser, testJobID, &model.RenderAlternateRequest{LyricsHash: e.hash})
	if err != nil {
		t.Fatal(err)
	}
	if ok, _, err := e.svc.ClaimRun(context.Background(), resp.JobID); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := e.svc.CancelRender(context.Background(), altUser, resp.JobID); err != nil {
		t.Fatal(err)
	}
	if len(e.fake.Refunds) != 0 {
		t.Errorf("a running cancel keeps the charge: %+v", e.fake.Refunds)
	}
	if got := e.source(t).Alternate.ClaimedBy; got != resp.JobID {
		t.Errorf("ClaimedBy = %q, want kept", got)
	}
}
