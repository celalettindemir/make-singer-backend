package social

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/makeasinger/api/internal/identity"
)

// testPool connects to the local Postgres, applies the social migrations
// and empties the social tables. The test is skipped when Postgres is absent
// (same pattern and SAME default DSN as the identity tests). TRUNCATE touches
// only the social.* tables; it does not affect the public tables of the
// identity tests.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("AUTH_TEST_DB_URL")
	if dsn == "" {
		dsn = "postgres://postgres:kimlik-test-yerel@localhost:55432/postgres?sslmode=disable"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	pool, err := identity.Connect(ctx, dsn)
	if err != nil {
		t.Skip("no local Postgres, skipping")
	}
	t.Cleanup(pool.Close)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if _, err := pool.Exec(context.Background(),
		`TRUNCATE social.blocks, social.suspensions, social.terms_acceptances, social.moderation_log, social.reports, social.comments, social.likes, social.follows, social.publications, social.profiles`); err != nil {
		t.Fatalf("could not truncate the social tables: %v", err)
	}
	return pool
}

func TestMigrations_EmbeddedAndSorted(t *testing.T) {
	names, err := migrationNames()
	if err != nil || len(names) == 0 {
		t.Fatalf("no migrations: %v %v", names, err)
	}
	for i := 1; i < len(names); i++ {
		if names[i-1] >= names[i] {
			t.Errorf("migrations are not sorted: %q, %q", names[i-1], names[i])
		}
	}
	content, err := migrationFS.ReadFile("migrations/001_social.sql")
	if err != nil {
		t.Fatalf("could not read 001_social.sql: %v", err)
	}
	for _, table := range []string{"social.profiles", "social.publications", "social.likes", "social.follows", "social.comments", "social.reports"} {
		if !strings.Contains(string(content), "CREATE TABLE IF NOT EXISTS "+table) {
			t.Errorf("migration %s does not create the table", table)
		}
	}
	if strings.Contains(string(content), "REFERENCES users") || strings.Contains(string(content), "public.users") {
		t.Error("social tables must not have an FK to public.users")
	}
}

// Migrate must not fail when it runs twice (replicas start first).
func TestMigrate_RunsTwiceAndCreatesTables(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'social'
		  AND table_name IN ('profiles','publications','likes','follows','comments','reports','schema_migrations')`,
	).Scan(&count); err != nil {
		t.Fatalf("could not count the tables: %v", err)
	}
	if count != 7 {
		t.Fatalf("expected 7 social tables, got %d", count)
	}
}

// Deleting a publication also deletes its likes, comments and reports (in-schema cascade).
func TestMigrate_DeletingPublicationCascades(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	pubID := "7a1c2a9e-1b2c-4d3e-8f9a-0b1c2d3e4f5a"
	person := "8b1c2a9e-1b2c-4d3e-8f9a-0b1c2d3e4f5a"
	if _, err := pool.Exec(ctx, `
		INSERT INTO social.publications (id, slug, owner_id, title, genre, bpm, key_tonic, key_mode, duration_sec,
			visibility, backing_enabled, comments_enabled, lyrics, structure, preparation, status)
		VALUES ($1, 'Abcd1234', $2, 'b', 'pop', 120, 'A', 'minor', 60, 'public', false, true,
			'{}', '[]', '{}', 'published')`, pubID, person); err != nil {
		t.Fatalf("could not add the publication: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO social.likes (user_id, publication_id) VALUES ($1, $2)`, person, pubID); err != nil {
		t.Fatalf("like: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO social.comments (id, publication_id, author_id, text) VALUES (gen_random_uuid(), $1, $2, 'm')`, pubID, person); err != nil {
		t.Fatalf("comment: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO social.reports (id, reporter_id, target_type, target_id, publication_id, reason) VALUES (gen_random_uuid(), $1, 'publication', $2, $2, 'spam')`, person, pubID); err != nil {
		t.Fatalf("report: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM social.publications WHERE id = $1`, pubID); err != nil {
		t.Fatalf("could not delete the publication: %v", err)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM social.likes) + (SELECT count(*) FROM social.comments) + (SELECT count(*) FROM social.reports)`).Scan(&remaining); err != nil {
		t.Fatalf("count: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("cascade did not work, %d rows left", remaining)
	}
}

func TestMigrate_003_Constraints(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_constraint WHERE conname = 'reports_reporter_id_target_type_target_id_key'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("old unique constraint still present: n=%d err=%v", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_indexes WHERE schemaname='social' AND indexname = 'reports_open_unique'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("reports_open_unique missing: n=%d err=%v", n, err)
	}
	ins := func(target, pub string, status, result string) error {
		pubArg := any(nil)
		if pub != "" {
			pubArg = pub
		}
		resArg := any(nil)
		if result != "" {
			resArg = result
		}
		_, err := pool.Exec(ctx, `
			INSERT INTO social.reports (id, reporter_id, target_type, target_id, publication_id, reason, status, result)
			VALUES (gen_random_uuid(), gen_random_uuid(), $1, gen_random_uuid(), $2::uuid, 'spam', $3, $4)`,
			target, pubArg, status, resArg)
		return err
	}
	if err := ins("profile", "", "open", ""); err != nil {
		t.Fatalf("profile report without publication: %v", err)
	}
	if err := ins("publication", "", "open", ""); err == nil {
		t.Fatal("publication report without publication_id must fail the CHECK")
	}
	if err := ins("profile", "", "closed", ""); err == nil {
		t.Fatal("closed report without result must fail the CHECK")
	}
}

func TestMigrate_003_ReopenAfterClose(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	var owner, pub string
	if err := pool.QueryRow(ctx, `SELECT gen_random_uuid()::text`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	reporter, target := owner, "00000000-0000-0000-0000-0000000000aa"
	_ = pub
	ins := func() error {
		_, err := pool.Exec(ctx, `
			INSERT INTO social.reports (id, reporter_id, target_type, target_id, reason)
			VALUES (gen_random_uuid(), $1, 'profile', $2, 'spam')`, reporter, target)
		return err
	}
	if err := ins(); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := ins(); err == nil {
		t.Fatal("second open report must violate uniqueness")
	}
	if _, err := pool.Exec(ctx, `UPDATE social.reports SET status='closed', result='dismissed', closed_by='a@b.c', closed_at=now()`); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := ins(); err != nil {
		t.Fatalf("reopen after close: %v", err)
	}
}
