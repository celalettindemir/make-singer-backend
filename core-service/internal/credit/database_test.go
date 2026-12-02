package credit

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/makeasinger/api/internal/identity"
)

// testPool connects to the local Postgres, applies the credit migrations
// and empties the credit tables. The test is skipped when Postgres is absent
// (same pattern and SAME default DSN as the social tests). TRUNCATE touches
// only the credit.* tables.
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
		`TRUNCATE credit.accounts, credit.movements, credit.actions, credit.subscriptions, credit.purchases,
			credit.lots, credit.lot_movements, credit.campaigns, credit.campaign_participations`); err != nil {
		t.Fatalf("could not truncate the credit tables: %v", err)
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
	content, err := migrationFS.ReadFile("migrations/001_credit.sql")
	if err != nil {
		t.Fatalf("could not read 001_credit.sql: %v", err)
	}
	for _, table := range []string{"credit.accounts", "credit.movements", "credit.actions", "credit.subscriptions", "credit.purchases"} {
		if !strings.Contains(string(content), "CREATE TABLE IF NOT EXISTS "+table) {
			t.Errorf("migration does not create %s", table)
		}
	}
	if strings.Contains(string(content), "REFERENCES users") || strings.Contains(string(content), "public.users") {
		t.Error("credit tables must not have an FK to public.users")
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
		WHERE table_schema = 'credit'
		  AND table_name IN ('accounts','movements','actions','subscriptions','purchases','schema_migrations')`,
	).Scan(&count); err != nil {
		t.Fatalf("could not count the tables: %v", err)
	}
	if count != 6 {
		t.Fatalf("expected 6 credit tables, got %d", count)
	}
	var idx int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_indexes
		WHERE schemaname = 'credit'
		  AND indexname IN ('subscriptions_user_idx','purchases_user_idx','actions_created_idx')`,
	).Scan(&idx); err != nil {
		t.Fatalf("could not count the indexes: %v", err)
	}
	if idx != 3 {
		t.Fatalf("expected 3 indexes from migration 002, got %d", idx)
	}
}

func TestCosts_Of(t *testing.T) {
	c := Costs{RenderMix: 23, RenderFocus: 43, RenderStems: 63, LyricsGenerate: 2, LyricsRewrite: 1}
	cases := map[Operation]int{
		OpRenderMix: 23, OpRenderFocus: 43, OpRenderStems: 63,
		OpLyricsGenerate: 2, OpLyricsRewrite: 1, Operation("bogus"): 0,
	}
	for op, want := range cases {
		if got := c.Of(op); got != want {
			t.Errorf("Of(%q) = %d, want %d", op, got, want)
		}
	}
}

// Migration 003 creates the lot and campaign tables, replaces the buckets
// with debt and widens the movement kinds.
func TestMigrations_003CreatesLotTables(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	var tables int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.tables
		WHERE table_schema = 'credit'
		  AND table_name IN ('lots','lot_movements','campaigns','campaign_participations')`,
	).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 4 {
		t.Fatalf("expected 4 new tables, got %d", tables)
	}
	column := func(table, name string) bool {
		var n int
		if err := pool.QueryRow(ctx, `
			SELECT count(*) FROM information_schema.columns
			WHERE table_schema = 'credit' AND table_name = $1 AND column_name = $2`, table, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	for _, c := range [][2]string{
		{"accounts", "debt"}, {"movements", "amount"}, {"movements", "actor"}, {"movements", "note"},
		{"movements", "campaign_id"}, {"movements", "project_id"}, {"movements", "tier"}, {"lots", "refunded"},
		{"subscriptions", "next_product"}, {"lots", "expiry_processed"},
	} {
		if !column(c[0], c[1]) {
			t.Errorf("missing column credit.%s.%s", c[0], c[1])
		}
	}
	for _, c := range [][2]string{
		{"accounts", "plan_balance"}, {"accounts", "permanent_balance"}, {"accounts", "plan_period_end"},
		{"accounts", "gift_received"}, {"movements", "plan_delta"}, {"movements", "permanent_delta"},
	} {
		if column(c[0], c[1]) {
			t.Errorf("v1 column credit.%s.%s still exists", c[0], c[1])
		}
	}
	var idx int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM pg_indexes WHERE schemaname = 'credit'
		  AND indexname IN ('lots_user_expires_idx','movements_created_idx','campaigns_single_active_idx')`,
	).Scan(&idx); err != nil {
		t.Fatal(err)
	}
	if idx != 3 {
		t.Fatalf("expected 3 indexes from migration 003, got %d", idx)
	}
	u := "00000000-0000-0000-0000-000000000003"
	if _, err := pool.Exec(ctx, `
		INSERT INTO credit.movements (user_id, kind, ref, amount) VALUES ($1, 'plan_lapse', 'm003', -5)`, u); err != nil {
		t.Fatalf("plan_lapse must be accepted: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO credit.movements (user_id, kind, ref, amount) VALUES ($1, 'gift', 'm003', 5)`, u); err == nil {
		t.Error("gift must be rejected")
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO credit.movements (user_id, kind, ref, amount, tier) VALUES ($1, 'plan_refill', 'm003k', 5, 'gold')`, u); err == nil {
		t.Error("an unknown tier must be rejected")
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO credit.movements (user_id, kind, ref, amount, tier, project_id)
		VALUES ($1, 'plan_refill', 'm003t', 5, 'pro', gen_random_uuid())`, u); err != nil {
		t.Errorf("tier pro with a project id must be accepted: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO credit.lots (user_id, source, ref, initial_amount, remaining) VALUES ($1, 'refund', 'm003', 5, 5)`, u); err == nil {
		t.Error("lot source refund must be rejected")
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO credit.lots (user_id, source, ref, initial_amount, remaining) VALUES ($1, 'pack', 'm003', 5, 6)`, u); err == nil {
		t.Error("remaining above initial_amount must be rejected")
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO credit.subscriptions (store, original_transaction_id, product, status, environment)
		VALUES ('apple', 'm003', 'plan.monthly', 'active', 'Production')`); err == nil {
		t.Error("unknown subscription product must be rejected")
	}
	ins := `INSERT INTO credit.campaigns (name, quota, per_user, validity_days, status, started_at, created_by)
		VALUES ('k', 10, 24, 30, 'active', now(), 'a@b.c')`
	if _, err := pool.Exec(ctx, ins); err != nil {
		t.Fatalf("first active campaign: %v", err)
	}
	if _, err := pool.Exec(ctx, ins); err == nil {
		t.Error("a second active campaign must be rejected")
	}
}
