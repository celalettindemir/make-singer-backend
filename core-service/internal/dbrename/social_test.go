package dbrename

import (
	"context"
	"embed"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/makeasinger/api/internal/social"
)

//go:embed testdata/legacy/social/*.sql
var legacySocialFS embed.FS

var legacySocialFiles = []string{"001_sosyal.sql", "002_hazirlik_baslangic.sql", "003_moderasyon.sql"}

// seedLegacySocial applies the byte copies of the old migration files into
// the sosyal schema and records them under their old names.
func seedLegacySocial(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE SCHEMA sosyal`,
		`CREATE TABLE sosyal.schema_migrations (
			version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range legacySocialFiles {
		script, err := legacySocialFS.ReadFile("testdata/legacy/social/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(script)); err != nil {
			t.Fatalf("legacy %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO sosyal.schema_migrations (version) VALUES ($1)`, name); err != nil {
			t.Fatal(err)
		}
	}
}

type legacySocialSeed struct{ owner, fan, pub, comment string }

// seedLegacySocialRows writes realistic Turkish rows: a published
// publication with Turkish JSONB keys, a like, a comment, a closed report and
// a moderation log row, plus a preparing publication and an open profile
// report to exercise the other values.
func seedLegacySocialRows(t *testing.T, pool *pgxpool.Pool) legacySocialSeed {
	t.Helper()
	ctx := context.Background()
	s := legacySocialSeed{owner: uuid.NewString(), fan: uuid.NewString(), pub: uuid.NewString(), comment: uuid.NewString()}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	exec(`INSERT INTO sosyal.profil (kullanici_id, kullanici_adi, gorunen_ad) VALUES ($1, 'sahip', 'Sahip'), ($2, 'hayran', 'Hayran')`,
		s.owner, s.fan)
	exec(`INSERT INTO sosyal.yayin (id, slug, sahip_id, baslik, tur, bpm, ton_tonik, ton_mod, sure_sn, gorunurluk,
			altyapi_acik, yorum_acik, sozler, yapi, stem_listesi, hazirlik, master_anahtari, durum)
		VALUES ($1, 'Abcd1234', $2, 'Sarki', 'pop', 120, 'A', 'minor', 90, 'herkes', true, true,
			'{"bolumler":[{"bolumId":"s1","tur":"nakarat","satirlar":["ilk satir","ikinci satir"]}]}',
			'[{"id":"s1","tur":"nakarat","olcu":8}]',
			'[{"id":"d","enstruman":"Davul","sure":12.5,"anahtar":"sosyal/x/stems/d.mp3"}]',
			'{"masterKey":"m.wav","stems":[{"id":"d","enstruman":"Davul","sure":12.5,"key":"stems/d.mp3"}]}',
			'sosyal/x/master.wav', 'yayinda')`, s.pub, s.owner)
	exec(`INSERT INTO sosyal.yayin (id, slug, sahip_id, baslik, tur, bpm, ton_tonik, ton_mod, sure_sn, gorunurluk,
			altyapi_acik, yorum_acik, sozler, yapi, hazirlik, durum)
		VALUES ($1, 'Efgh5678', $2, 'Hazir degil', 'rock', 100, 'C', 'major', 60, 'takipciler', false, false,
			'{"bolumler":[]}', '[]', '{"masterKey":"","stems":[]}', 'hazirlaniyor')`, uuid.NewString(), s.owner)
	exec(`INSERT INTO sosyal.begeni (kullanici_id, yayin_id) VALUES ($1, $2)`, s.fan, s.pub)
	exec(`INSERT INTO sosyal.yorum (id, yayin_id, yazar_id, metin, zaman_ms) VALUES ($1, $2, $3, 'guzel olmus', 1500)`,
		s.comment, s.pub, s.fan)
	exec(`INSERT INTO sosyal.sikayet (id, bildiren_id, hedef_turu, hedef_id, yayin_id, neden, durum, sonuc, kapatan, kapanma)
		VALUES ($1, $2, 'yayin', $3, $3, 'taciz', 'kapali', 'asilsiz', 'a@b.c', now())`,
		uuid.NewString(), s.fan, s.pub)
	exec(`INSERT INTO sosyal.sikayet (id, bildiren_id, hedef_turu, hedef_id, neden)
		VALUES ($1, $2, 'profil', $3, 'spam')`, uuid.NewString(), s.fan, s.owner)
	exec(`INSERT INTO sosyal.moderasyon_kaydi (id, admin_eposta, eylem, hedef_turu, hedef_id, hedef_kullanici_id, "not")
		VALUES ($1, 'a@b.c', 'profil_temizle', 'profil', $2, $2, 'temizlik')`, uuid.NewString(), s.owner)
	exec(`INSERT INTO sosyal.askiya_alma (kullanici_id, admin_eposta, neden) VALUES ($1, 'a@b.c', 'spam')`, s.fan)
	exec(`INSERT INTO sosyal.kosul_onayi (kullanici_id, surum) VALUES ($1, '2026-11')`, s.fan)
	return s
}

func TestBootstrap_SocialRename(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacySocial(t, pool)
	seed := seedLegacySocialRows(t, pool)

	if err := Run(ctx, pool, ""); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := social.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	store := social.NewPostgresStore(pool)
	pub, err := store.GetPublication(ctx, seed.pub, seed.fan)
	if err != nil {
		t.Fatalf("GetPublication: %v", err)
	}
	if pub.Visibility != "public" || pub.Status != "published" {
		t.Errorf("visibility/status = %q/%q", pub.Visibility, pub.Status)
	}
	if len(pub.Lyrics.Sections) != 1 || pub.Lyrics.Sections[0].SectionID != "s1" ||
		pub.Lyrics.Sections[0].Type != "nakarat" || len(pub.Lyrics.Sections[0].Lines) != 2 ||
		pub.Lyrics.Sections[0].Lines[0] != "ilk satir" {
		t.Errorf("lyrics = %+v", pub.Lyrics)
	}
	if len(pub.Structure) != 1 || pub.Structure[0].Type != "nakarat" || pub.Structure[0].Bars != 8 {
		t.Errorf("structure = %+v", pub.Structure)
	}
	if pub.LikeCount != 1 || pub.Genre != "pop" || pub.MusicalKey.Tonic != "A" || !pub.BackingEnabled {
		t.Errorf("summary = %+v", pub.PublicationSummary)
	}
	stems, err := store.ListStems(ctx, seed.pub)
	if err != nil || len(stems) != 1 || stems[0].Instrument != "Davul" || stems[0].Key != "sosyal/x/stems/d.mp3" ||
		stems[0].Duration != 12.5 {
		t.Errorf("stems = %+v, %v", stems, err)
	}
	prep, err := store.GetPreparation(ctx, seed.pub)
	if err != nil || prep.Preparation.MasterKey != "m.wav" || len(prep.Preparation.Stems) != 1 ||
		prep.Preparation.Stems[0].Instrument != "Davul" || prep.Preparation.Stems[0].Key != "stems/d.mp3" {
		t.Errorf("preparation = %+v, %v", prep, err)
	}
	comments, err := store.ListComments(ctx, seed.pub, seed.fan, nil, 10)
	if err != nil || len(comments) != 1 || comments[0].Text != "guzel olmus" || comments[0].TimeMs == nil || *comments[0].TimeMs != 1500 {
		t.Errorf("comments = %+v, %v", comments, err)
	}

	scalar := func(sql string, args ...any) string {
		t.Helper()
		var v string
		if err := pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return v
	}
	if got := scalar(`SELECT reason || '/' || status || '/' || result || '/' || target_type FROM social.reports WHERE result IS NOT NULL`); got != "harassment/closed/dismissed/publication" {
		t.Errorf("closed report = %q", got)
	}
	if got := scalar(`SELECT status || '/' || target_type FROM social.reports WHERE result IS NULL`); got != "open/profile" {
		t.Errorf("open report = %q", got)
	}
	if got := scalar(`SELECT action || '/' || target_type || '/' || note FROM social.moderation_log`); got != "clean_profile/profile/temizlik" {
		t.Errorf("moderation row = %q", got)
	}
	if got := scalar(`SELECT status || '/' || visibility FROM social.publications WHERE slug = 'Efgh5678'`); got != "preparing/followers" {
		t.Errorf("preparing publication = %q", got)
	}
	if got := scalar(`SELECT version FROM social.terms_acceptances`); got != "2026-11" {
		t.Errorf("terms version = %q", got)
	}

	var versionRows []string
	rows, err := pool.Query(ctx, `SELECT version FROM social.schema_migrations ORDER BY version`)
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
	if want := []string{"001_social.sql", "002_preparation_started.sql", "003_moderation.sql", "004_world.sql"}; !equalStrings(versionRows, want) {
		t.Errorf("social.schema_migrations = %v, want %v", versionRows, want)
	}
	if relationExists(t, pool, "sosyal.yayin") {
		t.Error("sosyal.yayin still exists")
	}
	assertSchemaMatchesFresh(t, pool, "social", social.Migrate)
}

func TestBootstrap_SocialJSONNoTurkishKeys(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacySocial(t, pool)
	seedLegacySocialRows(t, pool)
	if err := Run(ctx, pool, ""); err != nil {
		t.Fatalf("Run: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM social.publications
		WHERE lyrics::text ~ '"(bolumler|satirlar|bolumId)"'
		   OR structure::text ~ '"(tur|olcu)"'
		   OR stem_list::text ~ '"(enstruman|sure|anahtar)"'
		   OR preparation::text ~ '"(enstruman|sure)"'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d publications still have Turkish JSON keys", n)
	}
}

// A converted database must accept a second Run without changes, and the
// recursive key renamer must leave no function behind.
func TestBootstrap_SocialIdempotent(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacySocial(t, pool)
	seedLegacySocialRows(t, pool)
	for i := 0; i < 2; i++ {
		if err := Run(ctx, pool, ""); err != nil {
			t.Fatalf("Run %d: %v", i, err)
		}
	}
	if err := social.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM social.publications WHERE status = 'published'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("published = %d, %v", n, err)
	}
}
