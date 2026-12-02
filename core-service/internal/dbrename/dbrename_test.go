package dbrename

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"embed"
	"encoding/pem"
	"net/url"
	"os"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/makeasinger/api/internal/config"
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

// catalogSnapshot lists the structure of a schema: relations, columns (name,
// type, nullability, default), indexes and constraints, as sorted lines.
func catalogSnapshot(t *testing.T, pool *pgxpool.Pool, schema string) []string {
	t.Helper()
	queries := []string{
		`SELECT 'relation ' || c.relname || ' ' || c.relkind::text
		   FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		  WHERE n.nspname = $1 AND c.relkind IN ('r','i','S','v','m')`,
		`SELECT 'column ' || c.relname || '.' || a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
		        || ' notnull=' || a.attnotnull || ' default=' || coalesce(pg_get_expr(d.adbin, d.adrelid), '')
		   FROM pg_attribute a
		   JOIN pg_class c ON c.oid = a.attrelid
		   JOIN pg_namespace n ON n.oid = c.relnamespace
		   LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		  WHERE n.nspname = $1 AND c.relkind = 'r' AND a.attnum > 0 AND NOT a.attisdropped`,
		`SELECT 'index ' || indexname || ' ' || indexdef FROM pg_indexes WHERE schemaname = $1`,
		`SELECT 'constraint ' || c.relname || '.' || k.conname || ' ' || pg_get_constraintdef(k.oid)
		   FROM pg_constraint k
		   JOIN pg_class c ON c.oid = k.conrelid
		   JOIN pg_namespace n ON n.oid = c.relnamespace
		  WHERE n.nspname = $1`,
	}
	var out []string
	for _, q := range queries {
		rows, err := pool.Query(context.Background(), q, schema)
		if err != nil {
			t.Fatalf("catalog query: %v", err)
		}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			out = append(out, line)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	sort.Strings(out)
	return out
}

// assertSchemaMatchesFresh compares the catalog of schema in the converted
// database with a database built from scratch by migrate. Steps for other
// schemas reuse it: a converted database must be indistinguishable from a
// fresh one.
func assertSchemaMatchesFresh(t *testing.T, converted *pgxpool.Pool, schema string,
	migrate func(context.Context, *pgxpool.Pool) error) {
	t.Helper()
	fresh := newTestPool(t)
	if err := migrate(context.Background(), fresh); err != nil {
		t.Fatalf("fresh migrate: %v", err)
	}
	got := catalogSnapshot(t, converted, schema)
	want := catalogSnapshot(t, fresh, schema)
	if len(want) == 0 {
		t.Fatalf("fresh schema %q has an empty catalog", schema)
	}
	gotSet := map[string]bool{}
	for _, l := range got {
		gotSet[l] = true
	}
	wantSet := map[string]bool{}
	for _, l := range want {
		wantSet[l] = true
		if !gotSet[l] {
			t.Errorf("converted schema %q is missing: %s", schema, l)
		}
	}
	for _, l := range got {
		if !wantSet[l] {
			t.Errorf("converted schema %q has an extra: %s", schema, l)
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
	assertSchemaMatchesFresh(t, pool, "public", identity.Migrate)
}

func TestBootstrap_Idempotent(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyIdentity(t, pool)
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email) VALUES ($1, 'c@ornek.com')`, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO federe_kimlikler (saglayici, sub, user_id) VALUES ('google', 'sub-2', $1)`, userID); err != nil {
		t.Fatal(err)
	}
	if err := Run(ctx, pool, "makesinger-mobile"); err != nil {
		t.Fatalf("Run #1: %v", err)
	}
	if err := identity.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	before := catalogSnapshot(t, pool, "public")
	for i := 2; i <= 3; i++ {
		if err := Run(ctx, pool, "makesinger-mobile"); err != nil {
			t.Fatalf("Run #%d: %v", i, err)
		}
	}
	if after := catalogSnapshot(t, pool, "public"); !equalStrings(before, after) {
		t.Errorf("catalog changed after repeated Run:\nbefore %v\nafter  %v", before, after)
	}
	var n int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM federated_identities WHERE provider = 'google' AND sub = 'sub-2'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("federated row count = %d (err %v), want 1", n, err)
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
	seeds := []struct {
		client   string
		audience []string
	}{
		{"makesinger-mobil", []string{"makesinger-mobil"}},
		{"admin-web", []string{"admin-web"}},
		{"admin-web", []string{"admin-web", "makesinger-mobil"}},
	}
	for i, seed := range seeds {
		if _, err := pool.Exec(ctx,
			`INSERT INTO refresh_tokens (id, family_id, user_id, client_id, token_hash, audience, auth_time, expires_at)
			 VALUES ($1, $2, $3, $4, $5, $6, now(), now() + interval '1 day')`,
			uuid.NewString(), uuid.NewString(), userID, seed.client, []byte{byte(i)}, seed.audience); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := Run(ctx, pool, "makesinger-mobile"); err != nil {
			t.Fatalf("Run #%d: %v", i+1, err)
		}
	}
	rows, err := pool.Query(ctx, `SELECT client_id, array_to_string(audience, ',') FROM refresh_tokens ORDER BY token_hash`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var c, a string
		if err := rows.Scan(&c, &a); err != nil {
			t.Fatal(err)
		}
		got = append(got, c+"|"+a)
	}
	want := []string{
		"makesinger-mobile|makesinger-mobile",
		"admin-web|admin-web",
		"admin-web|admin-web,makesinger-mobile",
	}
	if !equalStrings(got, want) {
		t.Errorf("client_id|audience = %v, want %v", got, want)
	}
}

// A refresh after the conversion must produce a token request whose audience
// is the NEW client id: the library copies it into the access token's aud
// claim, and the verifier rejects the old id.
func TestBootstrap_RefreshAudienceAfterRun(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyIdentity(t, pool)
	userID := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO users (id, email) VALUES ($1, 'd@ornek.com')`, userID); err != nil {
		t.Fatal(err)
	}
	tokens := identity.NewPostgresTokenStore(pool, nil)
	raw, err := tokens.CreateRefresh(ctx, &identity.RefreshRecord{
		UserID:    userID,
		ClientID:  legacyClientID,
		Scopes:    []string{"openid", "offline_access"},
		Audience:  []string{legacyClientID},
		AMR:       []string{"pwd"},
		AuthTime:  time.Now().UTC(),
		ExpiresAt: time.Now().UTC().Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatalf("CreateRefresh: %v", err)
	}

	const newID = "makesinger-mobile"
	if err := Run(ctx, pool, newID); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := identity.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	keyPEM := func() string {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)}))
	}()
	signingKey, err := identity.LoadSigningKey(keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.AuthConfig{
		Issuer:     "https://makesinger-auth.ornek.dev",
		ClientID:   newID,
		AccessTTL:  15 * time.Minute,
		RefreshTTL: 1440 * time.Hour,
	}
	storage := identity.NewStorage(cfg, identity.NewPostgresUserStore(pool), tokens, nil, signingKey)
	req, err := storage.TokenRequestByRefreshToken(ctx, raw)
	if err != nil {
		t.Fatalf("TokenRequestByRefreshToken: %v", err)
	}
	if aud := req.GetAudience(); !equalStrings(aud, []string{newID}) {
		t.Errorf("audience = %v, want [%s]", aud, newID)
	}
	if req.GetClientID() != newID {
		t.Errorf("client id = %q, want %q", req.GetClientID(), newID)
	}
}

func TestOrderedSteps(t *testing.T) {
	saved := registry
	t.Cleanup(func() { registry = saved })
	noop := func(context.Context, pgx.Tx) (bool, error) { return false, nil }
	registry = []step{{name: "jobs", detect: noop}, {name: "identity", detect: noop}, {name: "social", detect: noop}}
	steps, err := orderedSteps(step{name: "clientID"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range steps {
		names = append(names, s.name)
	}
	if !equalStrings(names, []string{"identity", "social", "jobs", "clientID"}) {
		t.Errorf("order = %v", names)
	}
	registry = []step{{name: "unlisted", detect: noop}}
	if _, err := orderedSteps(step{name: "clientID"}); err == nil {
		t.Error("an unlisted step must be an error")
	}
}
