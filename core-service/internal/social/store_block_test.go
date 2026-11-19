package social

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func blockCount(t *testing.T, store *PostgresStore, blocker string) int {
	t.Helper()
	var n int
	if err := store.pool.QueryRow(context.Background(),
		`SELECT count(*) FROM sosyal.engel WHERE engelleyen_id = $1`, blocker).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func followCount(t *testing.T, store *PostgresStore, a, b string) int {
	t.Helper()
	var n int
	if err := store.pool.QueryRow(context.Background(), `
		SELECT count(*) FROM sosyal.takip
		 WHERE (takipci_id = $1 AND takip_edilen_id = $2) OR (takipci_id = $2 AND takip_edilen_id = $1)`, a, b).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestBlock_RemovesFollowsBothWaysAndIsIdempotent(t *testing.T) {
	store := NewPostgresStore(testPool(t))
	ctx := context.Background()
	a, b := uuid.NewString(), uuid.NewString()
	testInsertFollow(t, store.pool, a, b)
	testInsertFollow(t, store.pool, b, a)
	for i := 0; i < 2; i++ {
		if err := store.Block(ctx, a, b); err != nil {
			t.Fatalf("Block %d: %v", i, err)
		}
	}
	if blockCount(t, store, a) != 1 || followCount(t, store, a, b) != 0 {
		t.Fatalf("blocks=%d follows=%d", blockCount(t, store, a), followCount(t, store, a, b))
	}
}

func TestBlock_SelfIs422(t *testing.T) {
	store := NewPostgresStore(testPool(t))
	svc := NewService(store, &fakeQueue{}, nil, testR2())
	id := uuid.NewString()
	testInsertProfile(t, store, id, "kendim_"+id[:6])
	err := svc.SetBlock(context.Background(), id, "kendim_"+id[:6], true)
	if !errors.Is(err, ErrSelfBlock) {
		t.Fatalf("err = %v", err)
	}
	if blockCount(t, store, id) != 0 {
		t.Fatal("a self block must not be stored")
	}
}

func TestBlock_LimitIs1000(t *testing.T) {
	store := NewPostgresStore(testPool(t))
	ctx := context.Background()
	a := uuid.NewString()
	if _, err := store.pool.Exec(ctx, `
		INSERT INTO sosyal.engel (engelleyen_id, engellenen_id)
		SELECT $1, gen_random_uuid() FROM generate_series(1, 1000)`, a); err != nil {
		t.Fatal(err)
	}
	if err := store.Block(ctx, a, uuid.NewString()); !errors.Is(err, ErrBlockLimit) {
		t.Fatalf("the 1001st block: %v", err)
	}
	if blockCount(t, store, a) != 1000 {
		t.Fatalf("count = %d", blockCount(t, store, a))
	}
	// Repeating an existing block at the limit is still fine.
	var existing string
	if err := store.pool.QueryRow(ctx, `SELECT engellenen_id::text FROM sosyal.engel WHERE engelleyen_id = $1 LIMIT 1`, a).Scan(&existing); err != nil {
		t.Fatal(err)
	}
	if err := store.Block(ctx, a, existing); err != nil {
		t.Fatalf("re-blocking at the limit: %v", err)
	}
}

func TestBlock_TargetWhoBlockedMeStill204(t *testing.T) {
	store := NewPostgresStore(testPool(t))
	ctx := context.Background()
	a, b := uuid.NewString(), uuid.NewString()
	if err := store.Block(ctx, b, a); err != nil {
		t.Fatal(err)
	}
	if err := store.Block(ctx, a, b); err != nil {
		t.Fatalf("blocking someone who blocked me: %v", err)
	}
	if blockCount(t, store, a) != 1 || blockCount(t, store, b) != 1 {
		t.Fatal("both directions must be stored")
	}
}

func TestBlocked_PagesNewestFirst(t *testing.T) {
	store := NewPostgresStore(testPool(t))
	svc := NewService(store, &fakeQueue{}, nil, testR2())
	ctx := context.Background()
	me := uuid.NewString()
	base := time.Now().UTC().Truncate(time.Second)
	var newest string
	for i := 0; i < 25; i++ {
		id := uuid.NewString()
		testInsertProfile(t, store, id, "blk_"+id[:8])
		if _, err := store.pool.Exec(ctx,
			`INSERT INTO sosyal.engel (engelleyen_id, engellenen_id, olusturma) VALUES ($1, $2, $3)`,
			me, id, base.Add(-time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			newest = "blk_" + id[:8]
		}
	}
	// A blocked person with no profile (deleted account) is not listed.
	if _, err := store.pool.Exec(ctx,
		`INSERT INTO sosyal.engel (engelleyen_id, engellenen_id, olusturma) VALUES ($1, gen_random_uuid(), $2)`,
		me, base.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	first, err := svc.Blocked(ctx, me, "")
	if err != nil || len(first.Items) != 20 || first.NextCursor == nil || first.Items[0].Username != newest {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	if !first.Items[0].BlockedAt.Equal(base) {
		t.Fatalf("blockedAt = %v", first.Items[0].BlockedAt)
	}
	second, err := svc.Blocked(ctx, me, *first.NextCursor)
	if err != nil || len(second.Items) != 5 || second.NextCursor != nil {
		t.Fatalf("second page = %+v, %v", second, err)
	}
}

func TestUnblock_DoesNotRestoreFollows(t *testing.T) {
	store := NewPostgresStore(testPool(t))
	ctx := context.Background()
	a, b := uuid.NewString(), uuid.NewString()
	testInsertFollow(t, store.pool, a, b)
	if err := store.Block(ctx, a, b); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := store.Unblock(ctx, a, b); err != nil {
			t.Fatalf("Unblock %d: %v", i, err)
		}
	}
	if blockCount(t, store, a) != 0 || followCount(t, store, a, b) != 0 {
		t.Fatal("the block must go and the follow must stay gone")
	}
}
