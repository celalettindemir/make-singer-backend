package dbrename

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// This file converts the background-job schema (uretim -> jobs). It
// necessarily holds the old Turkish names and is exempt from the legacy-name
// guard.
//
// Unlike the credit and social steps there is nothing to translate inside
// the rows: the stored job kinds (render, master, lyrics, import), statuses
// (queued, running, succeeded, failed, canceled), event kinds (job.*,
// lyrics.*), device platforms (ios, android) and vocal-range sources
// (measured, assumed) were already English, and so are the keys inside the
// JSONB columns input, result and data (camelCase English, see model.Job,
// model.LyricsJobInput and the Emit calls). The step therefore only renames
// objects, and no CHECK constraint or partial-index predicate mentions a
// value that changes.

// jobsTables maps old table names to new ones (all inside the schema).
var jobsTables = [][2]string{
	{"isler", "jobs"},
	{"is_olaylari", "job_events"},
	{"cihazlar", "devices"},
	{"ses_araliklari", "vocal_ranges"},
}

// jobsColumns lists column renames per NEW table name.
var jobsColumns = []struct {
	table string
	cols  [][2]string
}{
	{"jobs", [][2]string{
		{"sahip", "owner"}, {"tur", "kind"}, {"durum", "status"}, {"ilerleme", "progress"},
		{"adim", "step"}, {"proje_id", "project_id"}, {"proje_adi", "project_name"},
		{"girdi", "input"}, {"sonuc", "result"}, {"hata", "error"}, {"hata_kodu", "error_code"},
		{"deneme", "attempt"}, {"son_seq", "last_seq"}, {"olusturma", "created_at"},
		{"baslama", "started_at"}, {"bitis", "finished_at"}, {"son_kullanma", "expires_at"},
	}},
	{"job_events", [][2]string{
		{"is_id", "job_id"}, {"tur", "kind"}, {"veri", "data"}, {"zaman", "created_at"},
	}},
	{"devices", [][2]string{
		{"sahip", "owner"}, {"dil", "language"}, {"surum", "version"}, {"guncelleme", "updated_at"},
	}},
	{"vocal_ranges", [][2]string{
		{"sahip", "owner"}, {"alt", "low"}, {"ust", "high"}, {"merkez", "center"},
		{"kaynak", "source"}, {"olcum", "measured_at"}, {"guncelleme", "updated_at"},
	}},
}

// jobsConstraints lists constraint renames: table (new name), old, new.
// Renaming a primary key renames its index as well.
var jobsConstraints = [][3]string{
	{"jobs", "isler_pkey", "jobs_pkey"},
	{"job_events", "is_olaylari_pkey", "job_events_pkey"},
	{"job_events", "is_olaylari_is_id_fkey", "job_events_job_id_fkey"},
	{"devices", "cihazlar_pkey", "devices_pkey"},
	{"vocal_ranges", "ses_araliklari_pkey", "vocal_ranges_pkey"},
}

// jobsIndexes lists the standalone index renames (old, new). The partial
// unique index keeps its predicate: Postgres rewrites it for the renamed
// columns.
var jobsIndexes = [][2]string{
	{"isler_sahip_olusturma", "jobs_owner_created"},
	{"isler_sozler_aktif", "jobs_active_lyrics"},
	{"isler_son_kullanma", "jobs_expires"},
	{"cihazlar_sahip", "devices_owner"},
}

func init() {
	register(step{
		name: "jobs",
		detect: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			var found bool
			err := tx.QueryRow(ctx, `SELECT to_regnamespace('uretim') IS NOT NULL`).Scan(&found)
			return found, err
		},
		apply:           applyJobs,
		migrationsTable: "jobs.schema_migrations",
		versions: map[string]string{
			"001_isler.sql":       "001_jobs.sql",
			"002_ses_araligi.sql": "002_vocal_ranges.sql",
		},
	})
}

func applyJobs(ctx context.Context, tx pgx.Tx) error {
	exec := func(sql string) error {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("%s: %w", sql, err)
		}
		return nil
	}
	if err := exec(`ALTER SCHEMA uretim RENAME TO jobs`); err != nil {
		return err
	}
	for _, t := range jobsTables {
		if err := exec(fmt.Sprintf(`ALTER TABLE jobs.%s RENAME TO %s`, t[0], t[1])); err != nil {
			return err
		}
	}
	// The tables have no serial columns, so there are no sequences to rename.
	for _, t := range jobsColumns {
		for _, c := range t.cols {
			if err := exec(fmt.Sprintf(`ALTER TABLE jobs.%s RENAME COLUMN %s TO %s`,
				t.table, pgx.Identifier{c[0]}.Sanitize(), pgx.Identifier{c[1]}.Sanitize())); err != nil {
				return err
			}
		}
	}
	for _, c := range jobsConstraints {
		if err := exec(fmt.Sprintf(`ALTER TABLE jobs.%s RENAME CONSTRAINT %s TO %s`, c[0], c[1], c[2])); err != nil {
			return err
		}
	}
	for _, i := range jobsIndexes {
		if err := exec(fmt.Sprintf(`ALTER INDEX jobs.%s RENAME TO %s`, i[0], i[1])); err != nil {
			return err
		}
	}
	return nil
}
