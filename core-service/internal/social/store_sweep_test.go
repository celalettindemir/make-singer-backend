package social

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestStore_RemovedPublicationsDue(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	owner := uuid.NewString()
	testInsertProfile(t, store, owner, "sweep_sahip")
	old := testInsertPublication(t, pool, testPublication{OwnerID: owner})
	recent := testInsertPublication(t, pool, testPublication{OwnerID: owner})
	cleaned := testInsertPublication(t, pool, testPublication{OwnerID: owner})
	live := testInsertPublication(t, pool, testPublication{OwnerID: owner})
	for id, age := range map[string]string{old: "31 days", recent: "29 days", cleaned: "40 days"} {
		if _, err := pool.Exec(ctx, `UPDATE social.publications SET removed_at = now() - $2::interval WHERE id = $1`, id, age); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE social.publications SET files_cleaned = true WHERE id = $1`, cleaned); err != nil {
		t.Fatal(err)
	}
	ids, err := store.RemovedPublicationsDue(ctx, 30*24*time.Hour, 50)
	if err != nil {
		t.Fatal(err)
	}
	has := func(id string) bool {
		for _, x := range ids {
			if x == id {
				return true
			}
		}
		return false
	}
	if !has(old) || has(recent) || has(cleaned) || has(live) {
		t.Fatalf("due = %v", ids)
	}
	if err := store.MarkFilesCleaned(ctx, old); err != nil {
		t.Fatal(err)
	}
	ids, _ = store.RemovedPublicationsDue(ctx, 30*24*time.Hour, 50)
	if has(old) {
		t.Fatalf("marked publication still due: %v", ids)
	}
}

func TestStore_PurgeModerationLog(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	for _, age := range []string{"366 days", "10 days"} {
		if _, err := pool.Exec(ctx, `INSERT INTO social.moderation_log (id, admin_email, action, created_at)
			VALUES ($1, 'sweep-test@x.y', 'suspend', now() - $2::interval)`, uuid.NewString(), age); err != nil {
			t.Fatal(err)
		}
	}
	n, err := store.PurgeModerationLog(ctx, 365*24*time.Hour)
	if err != nil || n < 1 {
		t.Fatalf("purged %d, %v", n, err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM social.moderation_log WHERE admin_email = 'sweep-test@x.y'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 1 {
		t.Fatalf("left = %d, want 1", left)
	}
}
