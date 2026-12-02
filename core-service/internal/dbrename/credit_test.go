package dbrename

import (
	"context"
	"embed"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/makeasinger/api/internal/credit"
)

//go:embed testdata/legacy/credit/*.sql
var legacyCreditFS embed.FS

var legacyCreditFiles = []string{"001_kredi.sql", "002_indeksler.sql", "003_dilim.sql", "004_ayar.sql"}

// seedLegacyCredit applies the byte copies of the old migration files into
// the kredi schema and records them under their old names.
func seedLegacyCredit(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE SCHEMA kredi`,
		`CREATE TABLE kredi.schema_migrations (
			version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range legacyCreditFiles {
		script, err := legacyCreditFS.ReadFile("testdata/legacy/credit/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(script)); err != nil {
			t.Fatalf("legacy %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO kredi.schema_migrations (version) VALUES ($1)`, name); err != nil {
			t.Fatal(err)
		}
	}
}

type legacyCreditSeed struct {
	user, project, token string
	campaignID           int64
	rawPayload           string
}

// seedLegacyCreditRows writes one account with a plan lot, a campaign lot,
// a pack lot and an admin lot, one movement of most kinds (including both
// expiry kinds), an active subscription, a credited purchase whose raw
// payload carries a Turkish-looking key that must stay, an active campaign
// with its participation, and the lyrics provider setting.
func seedLegacyCreditRows(t *testing.T, pool *pgxpool.Pool) legacyCreditSeed {
	t.Helper()
	ctx := context.Background()
	s := legacyCreditSeed{user: uuid.NewString(), project: uuid.NewString(),
		rawPayload: `{"signedTransactionInfo": "abc", "urun": "stays"}`}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	exec(`INSERT INTO kredi.hesap (kullanici_id, borc) VALUES ($1, 0)`, s.user)
	if err := pool.QueryRow(ctx, `SELECT magaza_token::text FROM kredi.hesap WHERE kullanici_id = $1`, s.user).Scan(&s.token); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO kredi.kampanya (ad, kota, kisi_basi, gecerlilik_gun, durum, baslangic, olusturan)
		VALUES ('Hosgeldin', 100, 20, 14, 'aktif', now(), 'a@b.c') RETURNING id`).Scan(&s.campaignID); err != nil {
		t.Fatal(err)
	}
	// lots: kaynak, ref, ilk_miktar, kalan, bitis
	exec(`INSERT INTO kredi.dilim (kullanici_id, kaynak, ref, ilk_miktar, kalan, bitis) VALUES
		($1, 'plan', 'apple:o1:1', 300, 288, now() + interval '30 days'),
		($1, 'kampanya', '1:u', 20, 20, now() + interval '14 days'),
		($1, 'paket', 'apple:pack1', 100, 100, NULL),
		($1, 'yonetici', 'req-1', 15, 15, now() + interval '60 days'),
		($1, 'plan', 'apple:o0:1', 50, 0, now() - interval '5 days')`, s.user)
	// movements
	for _, m := range []struct {
		tur, ref string
		amount   int
		reason   string
		tier     *string
	}{
		{"plan_dolum", "apple:o1:1", 300, "", ptr("plus")},
		{"render", "job-1", -12, "render_mix", nil},
		{"render_iade", "job-1", 12, "render_mix", nil},
		{"soz", s.user + ":act1", -2, "lyrics_generate", nil},
		{"soz_iade", s.user + ":act1", 2, "lyrics_generate", nil},
		{"master", "job-2", -3, "master", nil},
		{"master_iade", "job-2", 3, "master", nil},
		{"kampanya", "1:u", 20, "", nil},
		{"paket", "apple:pack1", 100, "", nil},
		{"yonetici", "req-1", 15, "", nil},
		{"plan_bitis", "apple:o0:1", -50, "", ptr("pro")},
		{"plan_sure", "9", -5, "", ptr("plus")},
		{"kampanya_sure", "8", -4, "", nil},
		{"yonetici_sure", "7", -3, "", nil},
		{"magaza_iade", "apple:pack0:refund", -10, "", nil},
	} {
		exec(`INSERT INTO kredi.hareket (kullanici_id, tur, ref, tutar, sebep, kademe, proje_id, kampanya_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			s.user, m.tur, m.ref, m.amount, m.reason, m.tier,
			map[bool]*string{true: &s.project}[m.tur == "render"],
			map[bool]*int64{true: &s.campaignID}[m.tur == "kampanya"])
	}
	exec(`INSERT INTO kredi.dilim_hareket (hareket_id, dilim_id, delta)
		SELECT h.id, d.id, h.tutar FROM kredi.hareket h JOIN kredi.dilim d ON d.ref = h.ref AND d.kullanici_id = h.kullanici_id
		WHERE h.tur IN ('plan_dolum', 'kampanya', 'paket', 'yonetici')`)
	exec(`INSERT INTO kredi.abonelik (kullanici_id, magaza, orijinal_islem_id, urun, durum, donem_sonu, ortam, sonraki_urun)
		VALUES ($1, 'apple', 'o1', 'plus.monthly', 'aktif', now() + interval '20 days', 'production', 'pro.monthly')`, s.user)
	exec(`INSERT INTO kredi.satin_alma (magaza, islem_id, kullanici_id, urun, kredi, durum, ortam, ham_yuk)
		VALUES ('apple', 'tx1', $1, 'credits.100', 100, 'kredilendi', 'production', $2::jsonb),
		       ('apple', 'tx2', NULL, 'credits.100', 100, 'sahipsiz', 'production', NULL),
		       ('google', 'tx3', $1, 'plus.monthly', 0, 'kaydedildi', 'production', NULL)`, s.user, s.rawPayload)
	exec(`INSERT INTO kredi.kampanya_katilim (kampanya_id, kullanici_id, eposta_karma, dilim_id)
		VALUES ($1, $2, 'hash1', (SELECT id FROM kredi.dilim WHERE ref = '1:u'))`, s.campaignID, s.user)
	exec(`INSERT INTO kredi.ayar (anahtar, deger, degistiren) VALUES ('lyrics_provider', 'groq', 'a@b.c')`)
	return s
}

func ptr[T any](v T) *T { return &v }

// legacyBalance computes the balance of the seeded user from the legacy
// tables, the way the old SQL did: live lots minus debt.
func legacyBalance(t *testing.T, pool *pgxpool.Pool, user string) int {
	t.Helper()
	var bal int
	if err := pool.QueryRow(context.Background(), `
		SELECT coalesce((SELECT sum(kalan) FROM kredi.dilim
		                  WHERE kullanici_id = $1 AND NOT sure_islendi AND (bitis IS NULL OR bitis > now())), 0)
		       - (SELECT borc FROM kredi.hesap WHERE kullanici_id = $1)`, user).Scan(&bal); err != nil {
		t.Fatal(err)
	}
	return bal
}

func TestBootstrap_CreditRename(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyCredit(t, pool)
	seed := seedLegacyCreditRows(t, pool)
	wantBalance := legacyBalance(t, pool, seed.user)
	if wantBalance != 288+20+100+15 {
		t.Fatalf("legacy balance = %d", wantBalance)
	}
	var wantMovementSum, wantMovements int
	if err := pool.QueryRow(ctx, `SELECT coalesce(sum(tutar), 0), count(*) FROM kredi.hareket`).Scan(&wantMovementSum, &wantMovements); err != nil {
		t.Fatal(err)
	}
	var wantLotSum int
	if err := pool.QueryRow(ctx, `SELECT sum(kalan) FROM kredi.dilim`).Scan(&wantLotSum); err != nil {
		t.Fatal(err)
	}

	if err := Run(ctx, pool, ""); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := credit.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	store := credit.NewPostgresStore(pool)
	svc := credit.NewService(store, credit.Settings{})
	summary, err := svc.Summary(ctx, seed.user)
	if err != nil {
		t.Fatalf("Summary: %v", err)
	}
	if summary.Balance != wantBalance || summary.Debt != 0 {
		t.Errorf("balance/debt = %d/%d, want %d/0", summary.Balance, summary.Debt, wantBalance)
	}
	if summary.StoreAccountToken != seed.token {
		t.Errorf("store token = %q, want %q", summary.StoreAccountToken, seed.token)
	}
	sources := map[string]int{}
	for _, l := range summary.Lots {
		sources[l.Source] += l.Amount
	}
	if len(summary.Lots) != 4 || sources["plan"] != 288 || sources["campaign"] != 20 || sources["pack"] != 100 || sources["admin"] != 15 {
		t.Errorf("lots = %+v", summary.Lots)
	}
	if summary.Plan == nil || summary.Plan.Status != "active" || summary.Plan.Tier != "plus" ||
		summary.Plan.PendingTier == nil || *summary.Plan.PendingTier != "pro" {
		t.Errorf("plan = %+v", summary.Plan)
	}
	if summary.Gift == nil || summary.Gift.Amount != 20 {
		t.Errorf("gift = %+v", summary.Gift)
	}

	history, err := svc.History(ctx, seed.user, "", "")
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	kinds := map[string]int{}
	for _, it := range history.Items {
		kinds[it.Kind]++
	}
	want := map[string]int{
		"plan_refill": 1, "render": 1, "render_refund": 1, "lyrics": 1, "lyrics_refund": 1, "master": 1,
		"master_refund": 1, "campaign_gift": 1, "pack": 1, "admin_adjust": 1, "plan_end": 1,
		"plan_expire": 1, "gift_expire": 1, "admin_expire": 1, "store_refund": 1,
	}
	if len(history.Items) != wantMovements || len(kinds) != len(want) {
		t.Errorf("history has %d items over %d kinds: %v", len(history.Items), len(kinds), kinds)
	}
	for k, n := range want {
		if kinds[k] != n {
			t.Errorf("history kind %q = %d, want %d", k, kinds[k], n)
		}
	}

	scalar := func(sql string, args ...any) string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return v
	}
	var gotMovementSum, gotMovements, gotLotSum int
	if err := pool.QueryRow(ctx, `SELECT coalesce(sum(amount), 0), count(*) FROM credit.movements`).Scan(&gotMovementSum, &gotMovements); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT sum(remaining) FROM credit.lots`).Scan(&gotLotSum); err != nil {
		t.Fatal(err)
	}
	if gotMovementSum != wantMovementSum || gotMovements != wantMovements || gotLotSum != wantLotSum {
		t.Errorf("movements %d/%d lots %d, want %d/%d lots %d",
			gotMovementSum, gotMovements, gotLotSum, wantMovementSum, wantMovements, wantLotSum)
	}
	if got := scalar(`SELECT value FROM credit.settings WHERE key = 'lyrics_provider'`); got != "groq" {
		t.Errorf("setting = %q", got)
	}
	if got := scalar(`SELECT string_agg(status, ',' ORDER BY transaction_id) FROM credit.purchases`); got != "credited,orphaned,recorded" {
		t.Errorf("purchase statuses = %q", got)
	}
	var raw []byte
	if err := pool.QueryRow(ctx, `SELECT raw_payload FROM credit.purchases WHERE transaction_id = 'tx1'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var rawGot, rawWant map[string]any
	if err := json.Unmarshal(raw, &rawGot); err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal([]byte(seed.rawPayload), &rawWant)
	if rawGot["urun"] != rawWant["urun"] || rawGot["signedTransactionInfo"] != rawWant["signedTransactionInfo"] || len(rawGot) != 2 {
		t.Errorf("raw_payload = %s, want %s unchanged", raw, seed.rawPayload)
	}
	if got := scalar(`SELECT status FROM credit.campaigns`); got != "active" {
		t.Errorf("campaign status = %q", got)
	}
	if got := scalar(`SELECT name || '/' || created_by FROM credit.campaigns`); got != "Hosgeldin/a@b.c" {
		t.Errorf("campaign row = %q", got)
	}
	if got := scalar(`SELECT status FROM credit.subscriptions`); got != "active" {
		t.Errorf("subscription status = %q", got)
	}
	if got := scalar(`SELECT lot_id::text FROM credit.campaign_participations`); got == "" {
		t.Error("participation lost its lot")
	}

	var versionRows []string
	rows, err := pool.Query(ctx, `SELECT version FROM credit.schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		versionRows = append(versionRows, v)
	}
	rows.Close()
	if want := []string{"001_credit.sql", "002_indexes.sql", "003_lots.sql", "004_settings.sql"}; !equalStrings(versionRows, want) {
		t.Errorf("credit.schema_migrations = %v, want %v", versionRows, want)
	}
	if relationExists(t, pool, "kredi.hesap") {
		t.Error("kredi.hesap still exists")
	}
	assertSchemaMatchesFresh(t, pool, "credit", credit.Migrate)
}

// Every stored value of the legacy CHECK sets is covered: the re-added
// CHECKs accept the converted rows (the step would have failed otherwise) and
// no old value is left behind.
func TestBootstrap_CreditNoTurkishValuesLeft(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyCredit(t, pool)
	seedLegacyCreditRows(t, pool)
	if err := Run(ctx, pool, ""); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM credit.movements WHERE kind ~ '(soz|iade|kampanya|paket|dolum|bitis|sure|yonetici)')
		     + (SELECT count(*) FROM credit.subscriptions WHERE status IN ('aktif','odeme_sorunu','ek_sure','bitti','iade'))
		     + (SELECT count(*) FROM credit.lots WHERE source IN ('kampanya','paket','yonetici'))
		     + (SELECT count(*) FROM credit.campaigns WHERE status IN ('aktif','kota_doldu','bitti','durduruldu'))
		     + (SELECT count(*) FROM credit.purchases WHERE status IN ('isleniyor','kredilendi','sahipsiz','kaydedildi','iade'))`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d rows still hold Turkish values", n)
	}
}

// A converted database must accept a second Run and a Migrate without changes.
func TestBootstrap_CreditIdempotent(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyCredit(t, pool)
	seed := seedLegacyCreditRows(t, pool)
	for i := 0; i < 2; i++ {
		if err := Run(ctx, pool, ""); err != nil {
			t.Fatalf("Run %d: %v", i, err)
		}
	}
	if err := credit.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	bal, err := credit.NewPostgresStore(pool).Balance(ctx, seed.user, time.Now())
	if err != nil || bal != 288+20+100+15 {
		t.Errorf("balance = %d, %v", bal, err)
	}
}
