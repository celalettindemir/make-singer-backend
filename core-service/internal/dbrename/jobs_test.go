package dbrename

import (
	"context"
	"embed"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/makeasinger/api/internal/jobs"
	"github.com/makeasinger/api/internal/model"
)

//go:embed testdata/legacy/jobs/*.sql
var legacyJobsFS embed.FS

var legacyJobsFiles = []string{"001_isler.sql", "002_ses_araligi.sql"}

// seedLegacyJobs applies the byte copies of the old migration files into the
// uretim schema and records them under their old names.
func seedLegacyJobs(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE SCHEMA uretim`,
		`CREATE TABLE uretim.schema_migrations (
			version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`,
	} {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range legacyJobsFiles {
		script, err := legacyJobsFS.ReadFile("testdata/legacy/jobs/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(script)); err != nil {
			t.Fatalf("legacy %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO uretim.schema_migrations (version) VALUES ($1)`, name); err != nil {
			t.Fatal(err)
		}
	}
}

type legacyJobsSeed struct {
	owner string
	// ids by kind/status label, e.g. "render/succeeded".
	ids    map[string]string
	events map[string][]string // job id -> event kinds in seq order
}

// seedLegacyJobsRows writes one job per stored kind (render, master, lyrics,
// import) and one per status (queued, running, succeeded, failed, canceled),
// each with the events the code derives for it, a payload and a result
// holding the English camelCase keys the code writes, an iOS and an Android
// device and a vocal range of each source.
func seedLegacyJobsRows(t *testing.T, pool *pgxpool.Pool) legacyJobsSeed {
	t.Helper()
	ctx := context.Background()
	s := legacyJobsSeed{owner: uuid.NewString(), ids: map[string]string{}, events: map[string][]string{}}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed: %v\n%s", err, sql)
		}
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	input := `{"ownerId":"` + s.owner + `","projectId":"p1","stemMode":"full","hum":{"humId":"h1"}}`
	result := `{"sections":[{"index":0,"status":"done","lines":["a","b"]}],"fileUrl":"k/x.wav"}`
	// kind, status, step, error text, error code, finished
	for i, j := range []struct {
		kind, status, step, errText, code string
		finished                          bool
	}{
		{"render", "queued", "", "", "", false},
		{"render", "running", "Starting", "", "", false},
		{"render", "succeeded", "done", "", "", true},
		{"master", "failed", "Finalizing...", "boom", "master_failed", true},
		{"lyrics", "canceled", "Writing lyrics", "", "", true},
		{"lyrics", "running", "Writing lyrics", "", "", false},
		{"import", "succeeded", "done", "", "", true},
		{"import", "failed", "separating", "bad audio", "import_unreadable", true},
	} {
		id := uuid.NewString()
		label := j.kind + "/" + j.status
		s.ids[label] = id
		var fin *time.Time
		if j.finished {
			fin = &now
		}
		project := "p1"
		if j.kind == "lyrics" && j.status == "running" {
			project = "p-active" // the partial unique index allows one active lyrics job per project
		}
		var errText, code, step any
		if j.errText != "" {
			errText, code = j.errText, j.code
		}
		if j.step != "" {
			step = j.step
		}
		exec(`INSERT INTO uretim.isler (id, sahip, tur, durum, ilerleme, adim, proje_id, proje_adi, girdi, sonuc,
			hata, hata_kodu, deneme, son_seq, olusturma, baslama, bitis, son_kullanma)
			VALUES ($1,$2,$3,$4,$5,$6,$7,'Şarkım',$8::jsonb,$9::jsonb,$10,$11,$12,$13,$14,$14,$15,$16)`,
			id, s.owner, j.kind, j.status, 10*i, step, project, input, result, errText, code, i%3, 2, now, fin,
			now.Add(30*24*time.Hour))
		kinds := []string{"job.queued", "job.progress"}
		datas := []string{`{}`, `{"progress":10,"step":"x"}`}
		switch j.status {
		case "succeeded":
			kinds[1], datas[1] = "job.succeeded", `{"failedSections":[1]}`
		case "failed":
			kinds[1], datas[1] = "job.failed", `{"code":"`+j.code+`"}`
		case "canceled":
			kinds[1], datas[1] = "job.canceled", `{}`
		}
		for n, k := range kinds {
			exec(`INSERT INTO uretim.is_olaylari (is_id, seq, tur, veri, zaman) VALUES ($1,$2,$3,$4::jsonb,$5)`,
				id, n+1, k, datas[n], now)
		}
		s.events[id] = kinds
	}
	// Event kinds only the lyrics worker emits.
	lyricsID := s.ids["lyrics/canceled"]
	for n, k := range []string{"lyrics.section_started", "lyrics.line", "lyrics.section_done", "lyrics.section_failed"} {
		exec(`INSERT INTO uretim.is_olaylari (is_id, seq, tur, veri, zaman) VALUES ($1,$2,$3,'{"section":0}'::jsonb,$4)`,
			lyricsID, n+3, k, now)
		s.events[lyricsID] = append(s.events[lyricsID], k)
	}
	exec(`INSERT INTO uretim.cihazlar (token, sahip, platform, dil, surum, guncelleme) VALUES
		('tok-ios', $1, 'ios', 'tr', '1.2.3', $2), ('tok-and', $1, 'android', 'en', '', $2)`, s.owner, now)
	exec(`INSERT INTO uretim.ses_araliklari (sahip, alt, ust, merkez, kaynak, olcum) VALUES ($1, 48, 72, 60, 'measured', $2)`,
		s.owner, now)
	exec(`INSERT INTO uretim.ses_araliklari (sahip, alt, ust, merkez, kaynak, olcum) VALUES ($1, 50, 70, 62, 'assumed', $2)`,
		uuid.NewString(), now)
	return s
}

func TestBootstrap_JobsRename(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyJobs(t, pool)
	seed := seedLegacyJobsRows(t, pool)

	if err := Run(ctx, pool, ""); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if err := jobs.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	store := jobs.NewPostgresStore(pool, nil)
	for label, id := range seed.ids {
		job, err := store.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get %s: %v", label, err)
		}
		wantKind, wantStatus, _ := splitLabel(label)
		if job.Type != wantKind || string(job.Status) != wantStatus {
			t.Errorf("%s: kind/status = %s/%s", label, job.Type, job.Status)
		}
		if job.OwnerID != seed.owner || job.ProjectName != "Şarkım" || job.LastSeq != 2 {
			t.Errorf("%s: job = %+v", label, job)
		}
		var payload map[string]any
		if err := json.Unmarshal(job.Payload, &payload); err != nil || payload["projectId"] != "p1" ||
			payload["hum"].(map[string]any)["humId"] != "h1" {
			t.Errorf("%s: payload = %s (%v)", label, job.Payload, err)
		}
		var res map[string]any
		if err := json.Unmarshal(job.Result, &res); err != nil || res["fileUrl"] != "k/x.wav" {
			t.Errorf("%s: result = %s (%v)", label, job.Result, err)
		}
		evs, err := store.EventsAfter(ctx, seed.owner, id, 0, 50)
		if err != nil {
			t.Fatalf("Events %s: %v", label, err)
		}
		want := seed.events[id]
		if len(evs) != len(want) {
			t.Fatalf("%s: %d events, want %d", label, len(evs), len(want))
		}
		for n, e := range evs {
			if e.Kind != want[n] || e.Seq != int64(n+1) || len(e.Data) == 0 {
				t.Errorf("%s: event %d = %+v, want kind %s", label, n, e, want[n])
			}
		}
	}
	failed, err := store.Get(ctx, seed.ids["master/failed"])
	if err != nil || failed.Error == nil || *failed.Error != "boom" || failed.ErrorCode != "master_failed" ||
		failed.CurrentStep != "Finalizing..." || failed.CompletedAt == nil || failed.StartedAt == nil {
		t.Errorf("failed master = %+v, %v", failed, err)
	}
	active, err := store.List(ctx, seed.owner, time.Now().Add(-time.Hour), 50)
	if err != nil || len(active) != len(seed.ids) {
		t.Errorf("List = %d jobs, %v", len(active), err)
	}
	// The partial unique index still guards one active lyrics job per project.
	dup := &model.Job{OwnerID: seed.owner, Type: model.JobTypeLyrics, ProjectID: "p-active"}
	if err := store.Create(ctx, dup); err == nil || jobs.ActiveJobID(err) != seed.ids["lyrics/running"] {
		t.Errorf("second active lyrics job: %v", err)
	}

	devices, err := store.Devices(ctx, seed.owner)
	if err != nil || len(devices) != 2 {
		t.Fatalf("Devices = %+v, %v", devices, err)
	}
	byToken := map[string]model.Device{}
	for _, d := range devices {
		byToken[d.Token] = d
	}
	if d := byToken["tok-ios"]; d.Platform != "ios" || d.Language != "tr" || d.AppVersion != "1.2.3" || d.UpdatedAt.IsZero() {
		t.Errorf("ios device = %+v", d)
	}
	if d := byToken["tok-and"]; d.Platform != "android" || d.Language != "en" || d.AppVersion != "" {
		t.Errorf("android device = %+v", d)
	}
	rng, err := store.GetVocalRange(ctx, seed.owner)
	if err != nil || rng == nil || rng.Low != 48 || rng.High != 72 || rng.ComfortCenter != 60 ||
		rng.Source != "measured" || rng.MeasuredAt.IsZero() {
		t.Errorf("vocal range = %+v, %v", rng, err)
	}

	var versionRows []string
	rows, err := pool.Query(ctx, `SELECT version FROM jobs.schema_migrations ORDER BY version`)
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
	if want := []string{"001_jobs.sql", "002_vocal_ranges.sql"}; !equalStrings(versionRows, want) {
		t.Errorf("jobs.schema_migrations = %v, want %v", versionRows, want)
	}
	if relationExists(t, pool, "uretim.isler") {
		t.Error("uretim.isler still exists")
	}
	assertSchemaMatchesFresh(t, pool, "jobs", jobs.Migrate)
}

func splitLabel(label string) (kind, status string, ok bool) {
	for i := 0; i < len(label); i++ {
		if label[i] == '/' {
			return label[:i], label[i+1:], true
		}
	}
	return label, "", false
}

// A converted database must accept a second Run and a Migrate without changes.
func TestBootstrap_JobsIdempotent(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyJobs(t, pool)
	seed := seedLegacyJobsRows(t, pool)
	for i := 0; i < 2; i++ {
		if err := Run(ctx, pool, ""); err != nil {
			t.Fatalf("Run %d: %v", i, err)
		}
	}
	if err := jobs.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs.jobs WHERE owner = $1`, seed.owner).Scan(&n); err != nil || n != len(seed.ids) {
		t.Errorf("jobs = %d, %v", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM jobs.schema_migrations`).Scan(&n); err != nil || n != 2 {
		t.Errorf("schema_migrations rows = %d, %v", n, err)
	}
}

// Nothing in the stored rows is Turkish after the step: the legacy sets were
// already English, so the step leaves every value as it was.
func TestBootstrap_JobsValuesUnchanged(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	seedLegacyJobs(t, pool)
	seedLegacyJobsRows(t, pool)
	type snap struct{ kinds, statuses, eventKinds, platforms, sources string }
	read := func(q string) string {
		var v string
		if err := pool.QueryRow(ctx, q).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := snap{
		read(`SELECT string_agg(DISTINCT tur, ',' ORDER BY tur) FROM uretim.isler`),
		read(`SELECT string_agg(DISTINCT durum, ',' ORDER BY durum) FROM uretim.isler`),
		read(`SELECT string_agg(DISTINCT tur, ',' ORDER BY tur) FROM uretim.is_olaylari`),
		read(`SELECT string_agg(DISTINCT platform, ',' ORDER BY platform) FROM uretim.cihazlar`),
		read(`SELECT string_agg(DISTINCT kaynak, ',' ORDER BY kaynak) FROM uretim.ses_araliklari`),
	}
	if err := Run(ctx, pool, ""); err != nil {
		t.Fatal(err)
	}
	after := snap{
		read(`SELECT string_agg(DISTINCT kind, ',' ORDER BY kind) FROM jobs.jobs`),
		read(`SELECT string_agg(DISTINCT status, ',' ORDER BY status) FROM jobs.jobs`),
		read(`SELECT string_agg(DISTINCT kind, ',' ORDER BY kind) FROM jobs.job_events`),
		read(`SELECT string_agg(DISTINCT platform, ',' ORDER BY platform) FROM jobs.devices`),
		read(`SELECT string_agg(DISTINCT source, ',' ORDER BY source) FROM jobs.vocal_ranges`),
	}
	if before != after {
		t.Errorf("values changed: before %+v, after %+v", before, after)
	}
	if before.kinds != "import,lyrics,master,render" ||
		before.statuses != "canceled,failed,queued,running,succeeded" ||
		before.eventKinds != "job.canceled,job.failed,job.progress,job.queued,job.succeeded,lyrics.line,lyrics.section_done,lyrics.section_failed,lyrics.section_started" ||
		before.platforms != "android,ios" || before.sources != "assumed,measured" {
		t.Errorf("seed does not cover every stored value: %+v", before)
	}
}
