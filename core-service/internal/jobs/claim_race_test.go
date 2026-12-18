package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/makeasinger/api/internal/config"
	"github.com/makeasinger/api/internal/credit"
	"github.com/makeasinger/api/internal/identity"
	"github.com/makeasinger/api/internal/jobs"
	"github.com/makeasinger/api/internal/model"
	"github.com/makeasinger/api/internal/service"
	"github.com/redis/go-redis/v9"
)

// A claim and a cancel race on one queued job in live Postgres: the row lock
// lets exactly one win. When the cancel wins the claim returns false and the
// job is refunded once; when the claim wins the charge is kept.
func TestRenderService_PostgresClaimCancelRace(t *testing.T) {
	dsn := os.Getenv("AUTH_TEST_DB_URL")
	if dsn == "" {
		dsn = "postgres://postgres:kimlik-test-yerel@localhost:55432/postgres?sslmode=disable"
	}
	cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pool, err := identity.Connect(cctx, dsn)
	if err != nil {
		t.Skip("no local Postgres, skipping")
	}
	t.Cleanup(pool.Close)
	if err := jobs.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `TRUNCATE jobs.jobs, jobs.job_events, jobs.devices`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store := jobs.NewPostgresStore(pool, nil)
	claimedWins, cancelWins := 0, 0
	for i := 0; i < 40; i++ {
		fake := &credit.FakeSpender{}
		s := service.NewRenderService(store, nil, nil, &config.R2Config{}).WithCredits(fake)
		id := uuid.NewString()
		if err := store.Create(ctx, &model.Job{ID: id, Type: model.JobTypeRender, OwnerID: "u1", Status: model.JobStatusQueued}); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var claimed bool
		var claimErr, cancelErr error
		wg.Add(2)
		go func() { defer wg.Done(); claimed, _, claimErr = s.ClaimRun(ctx, id) }()
		go func() { defer wg.Done(); _, cancelErr = s.CancelRender(ctx, "u1", id) }()
		wg.Wait()
		if claimErr != nil || cancelErr != nil {
			t.Fatalf("claim=%v cancel=%v", claimErr, cancelErr)
		}
		if st, _ := s.JobStatus(ctx, id); st != model.JobStatusCanceled {
			t.Fatalf("status = %s, want canceled", st)
		}
		if claimed {
			claimedWins++
			if len(fake.Refunds) != 0 {
				t.Fatalf("claimed job refunded: %+v", fake.Refunds)
			}
		} else {
			cancelWins++
			if len(fake.Refunds) != 1 {
				t.Fatalf("cancel-first job refunds = %+v, want one", fake.Refunds)
			}
		}
	}
	t.Logf("claim won %d, cancel won %d", claimedWins, cancelWins)
}

// Several StartAlternate calls on one source job in live Postgres: the row
// lock in UpdateWith lets exactly one claim the second track; the others
// answer "used", spend nothing and the source row carries one claimedBy.
func TestRenderService_PostgresAlternateClaimRace(t *testing.T) {
	dsn := os.Getenv("AUTH_TEST_DB_URL")
	if dsn == "" {
		dsn = "postgres://postgres:kimlik-test-yerel@localhost:55432/postgres?sslmode=disable"
	}
	cctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pool, err := identity.Connect(cctx, dsn)
	if err != nil {
		t.Skip("no local Postgres, skipping")
	}
	t.Cleanup(pool.Close)
	rdb := redis.NewClient(&redis.Options{Addr: "localhost:6379", DB: 12})
	if err := rdb.Ping(cctx).Err(); err != nil {
		t.Skip("no local Redis, skipping")
	}
	_ = rdb.FlushDB(context.Background()).Err()
	t.Cleanup(func() { _ = rdb.FlushDB(context.Background()).Err(); _ = rdb.Close() })
	aq := asynq.NewClient(asynq.RedisClientOpt{Addr: "localhost:6379", DB: 12})
	t.Cleanup(func() { _ = aq.Close() })

	if err := jobs.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `TRUNCATE jobs.jobs, jobs.job_events, jobs.devices`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store := jobs.NewPostgresStore(pool, nil)

	sections := []model.GuideSection{{ID: "verse-0", Type: "verse", Lines: []string{"Merhaba", "dünya"}}}
	payload := &model.RenderJobPayload{
		OwnerID: "u1", ProjectID: "p1", StemMode: model.StemModeMix,
		Vocal: &model.VocalRequest{Voice: model.VoiceFemale, Title: "T", Sections: sections},
	}
	pb, _ := json.Marshal(payload)
	rec := &model.RenderResultRecord{ID: "r1", StemMode: model.StemModeMix, Stems: []model.StemResultRecord{{ID: "s", FileKey: "k"}},
		Alternate: &model.AlternateTrackRecord{TaskID: "t1", AudioID: "a2", GeneratedAt: time.Now().Add(-time.Hour)}}
	rb, _ := json.Marshal(rec)

	for round := 0; round < 10; round++ {
		fake := &credit.FakeSpender{Bal: 100}
		s := service.NewRenderService(store, aq, nil, &config.R2Config{}).WithCredits(fake).
			WithAlternate(true, 312*time.Hour, service.AlternateCosts{Mix: 23, Alternate: 10})
		src := uuid.NewString()
		if err := store.Create(ctx, &model.Job{ID: src, Type: model.JobTypeRender, OwnerID: "u1", Status: model.JobStatusQueued, ProjectID: "p1", Payload: pb}); err != nil {
			t.Fatal(err)
		}
		if err := store.Update(ctx, src, func(j *model.Job) error {
			j.Status, j.Result = model.JobStatusSucceeded, rb
			return nil
		}); err != nil {
			t.Fatal(err)
		}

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
				_, err := s.StartAlternate(ctx, "u1", src, &model.RenderAlternateRequest{LyricsHash: model.LyricsHash(sections)})
				mu.Lock()
				defer mu.Unlock()
				var un service.ErrAlternateUnavailable
				switch {
				case err == nil:
					ok++
				case errors.As(err, &un) && un.Reason == "used":
					used++
				default:
					t.Errorf("unexpected error: %v", err)
				}
			}()
		}
		close(start)
		wg.Wait()
		if ok != 1 || used != n-1 {
			t.Fatalf("round %d: ok %d, used %d; want 1 and %d", round, ok, used, n-1)
		}
		if len(fake.Spends) != 1 || len(fake.Refunds) != 0 {
			t.Fatalf("round %d: spends %d refunds %d", round, len(fake.Spends), len(fake.Refunds))
		}
		j, err := store.Get(ctx, src)
		if err != nil {
			t.Fatal(err)
		}
		var got model.RenderResultRecord
		_ = json.Unmarshal(j.Result, &got)
		if got.Alternate == nil || got.Alternate.ClaimedBy == "" {
			t.Fatalf("round %d: source row carries no claim: %+v", round, got.Alternate)
		}
	}
}
