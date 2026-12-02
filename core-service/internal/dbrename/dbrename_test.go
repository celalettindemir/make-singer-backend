package dbrename

import (
	"context"
	"embed"
	"net/url"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/makeasinger/api/internal/identity"
)

//go:embed testdata/legacy/identity/*.sql
var legacyIdentityFS embed.FS

// newTestPool creates a throwaway database per test (the legacy tables live in
// the public schema, so a shared database would make tests interfere) and
// returns a pool on it. It skips when AUTH_TEST_DB_URL is unset or unreachable.
func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("AUTH_TEST_DB_URL")
	if dsn == "" {
		t.Skip("AUTH_TEST_DB_URL not set, skipping")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Skipf("no Postgres, skipping: %v", err)
	}
	defer admin.Close(ctx)

	name := "dbrename_" + uuid.NewString()[:8]
	if _, err := admin.Exec(ctx, `CREATE DATABASE `+name); err != nil {
		t.Fatalf("could not create the test database: %v", err)
	}
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), dsn)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		_, _ = c.Exec(context.Background(), `DROP DATABASE IF EXISTS `+name+` WITH (FORCE)`)
	})

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("could not parse AUTH_TEST_DB_URL: %v", err)
	}
	u.Path = "/" + name
	pool, err := identity.Connect(ctx, u.String())
	if err != nil {
		t.Fatalf("could not connect to the test database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func versions(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT version FROM schema_migrations`)
	if err != nil {
		t.Fatalf("could not read schema_migrations: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func wantNewIdentityVersions() []string {
	return []string{"001_users.sql", "002_refresh_index.sql", "003_federated_identities.sql"}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func relationExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// seedLegacyIdentity applies the byte copies of the old migration files and
// records them under their old names, like the old migrator did.
func seedLegacyIdentity(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `CREATE TABLE schema_migrations (
		version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"001_kullanici.sql", "002_refresh_indeks.sql", "003_federe_kimlik.sql"} {
		script, err := legacyIdentityFS.ReadFile("testdata/legacy/identity/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(script)); err != nil {
			t.Fatalf("legacy %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, name); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBootstrap_FreshDBNoop(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	if err := Run(ctx, pool, "makesinger-mobile"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := identity.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if got := versions(t, pool); !equalStrings(got, wantNewIdentityVersions()) {
		t.Errorf("schema_migrations = %v, want %v", got, wantNewIdentityVersions())
	}
	if relationExists(t, pool, "public.federe_kimlikler") {
		t.Error("federe_kimlikler exists on a fresh database")
	}
	if !relationExists(t, pool, "public.federated_identities") {
		t.Error("federated_identities is missing")
	}
}

func TestBootstrap_IdentityRename(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyIdentity(t, pool)
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, email) VALUES ($1, 'a@ornek.com')`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO federe_kimlikler (saglayici, sub, user_id) VALUES ('google', 'sub-1', $1)`, userID); err != nil {
		t.Fatal(err)
	}

	if err := Run(ctx, pool, "makesinger-mobile"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := identity.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	user, err := identity.NewPostgresFederatedStore(pool).UserByIdentity(ctx, "google", "sub-1")
	if err != nil {
		t.Fatalf("UserByIdentity: %v", err)
	}
	if user.ID != userID {
		t.Errorf("user id = %q, want %q", user.ID, userID)
	}
	if got := versions(t, pool); !equalStrings(got, wantNewIdentityVersions()) {
		t.Errorf("schema_migrations = %v, want %v", got, wantNewIdentityVersions())
	}
	if relationExists(t, pool, "public.federe_kimlikler") {
		t.Error("federe_kimlikler still exists")
	}
	for _, idx := range []string{
		"federated_identities_pkey", "federated_identities_user_idx", "federated_identities_user_provider_key",
	} {
		if !relationExists(t, pool, "public."+idx) {
			t.Errorf("index %s is missing", idx)
		}
	}
}

func TestBootstrap_Idempotent(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyIdentity(t, pool)
	for i := 0; i < 2; i++ {
		if err := Run(ctx, pool, "makesinger-mobile"); err != nil {
			t.Fatalf("Run #%d: %v", i+1, err)
		}
	}
	if err := identity.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := Run(ctx, pool, "makesinger-mobile"); err != nil {
		t.Fatalf("Run after Migrate: %v", err)
	}
	if got := versions(t, pool); !equalStrings(got, wantNewIdentityVersions()) {
		t.Errorf("schema_migrations = %v, want %v", got, wantNewIdentityVersions())
	}
}

func TestBootstrap_RefreshTokenClientID(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyIdentity(t, pool)
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, email) VALUES ($1, 'b@ornek.com')`, userID); err != nil {
		t.Fatal(err)
	}
	for i, client := range []string{"makesinger-mobil", "admin-web"} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO refresh_tokens (id, family_id, user_id, client_id, token_hash, auth_time, expires_at)
			 VALUES ($1, $2, $3, $4, $5, now(), now() + interval '1 day')`,
			uuid.NewString(), uuid.NewString(), userID, client, []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := Run(ctx, pool, "makesinger-mobile"); err != nil {
			t.Fatalf("Run #%d: %v", i+1, err)
		}
	}
	rows, err := pool.Query(ctx, `SELECT client_id FROM refresh_tokens ORDER BY token_hash`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		got = append(got, c)
	}
	if !equalStrings(got, []string{"makesinger-mobile", "admin-web"}) {
		t.Errorf("client ids = %v, want [makesinger-mobile admin-web]", got)
	}
}
