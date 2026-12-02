package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/makeasinger/api/internal/identity"
	"github.com/makeasinger/api/internal/social"
)

func TestRenameMigrate_RefusesNonEmptyLegacyQueues(t *testing.T) {
	mr := miniredis.RunT(t)
	opt := asynq.RedisClientOpt{Addr: mr.Addr()}
	in := asynq.NewInspector(opt)
	defer in.Close()
	var out bytes.Buffer
	if code := run(context.Background(), []string{"check-queues"}, &deps{inspector: in}, &out); code != exitOK {
		t.Fatalf("empty queues: exit %d, want 0\n%s", code, out.String())
	}

	c := asynq.NewClient(opt)
	defer c.Close()
	if _, err := c.Enqueue(asynq.NewTask("lyrics:generate", nil), asynq.Queue("soz")); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run(context.Background(), []string{"check-queues"}, &deps{inspector: in}, &out); code != exitQueuesNotEmpty {
		t.Fatalf("exit %d, want 2\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "queue soz: pending=1") {
		t.Errorf("output does not list the soz count:\n%s", out.String())
	}
}

func TestRenameMigrate_RedisMovesDurableKeysWithTTL(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	ctx := context.Background()
	d := &deps{rdb: rdb}
	if err := rdb.Set(ctx, "kimlik:at:x", "v", 600*time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	rdb.Set(ctx, "kimlik:silindi:u1", "1", 0)
	rdb.Set(ctx, "kimlik:kod:short", "1", time.Minute) // short-lived: not moved
	rdb.Set(ctx, "kimlik:oturum:s1", "{}", time.Hour)  // sessions log out: not moved

	var out bytes.Buffer
	if code := run(ctx, []string{"redis", "--dry-run"}, d, &out); code != exitOK {
		t.Fatalf("dry-run exit %d\n%s", code, out.String())
	}
	if rdb.Exists(ctx, "kimlik:at:x").Val() != 1 || rdb.Exists(ctx, "auth:at:x").Val() != 0 {
		t.Fatal("dry-run changed keys")
	}

	out.Reset()
	if code := run(ctx, []string{"redis"}, d, &out); code != exitOK {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	if rdb.Exists(ctx, "kimlik:at:x").Val() != 0 {
		t.Error("old key still present")
	}
	if ttl := rdb.TTL(ctx, "auth:at:x").Val(); ttl <= 590*time.Second {
		t.Errorf("TTL = %v, want > 590s", ttl)
	}
	if rdb.Exists(ctx, "auth:deleted:u1").Val() != 1 {
		t.Error("deleted marker not moved")
	}
	if ttl := rdb.TTL(ctx, "auth:deleted:u1").Val(); ttl > 0 {
		t.Errorf("persistent key gained a TTL: %v", ttl)
	}
	if rdb.Exists(ctx, "kimlik:kod:short").Val() != 1 {
		t.Error("short-lived key was touched")
	}
	if rdb.Exists(ctx, "kimlik:oturum:s1").Val() != 1 || rdb.Exists(ctx, "auth:session:s1").Val() != 0 {
		t.Error("session key was moved")
	}

	out.Reset()
	run(ctx, []string{"redis"}, d, &out)
	if !strings.Contains(out.String(), "kimlik:at:* -> auth:at:*: moved 0") {
		t.Errorf("second run should move 0:\n%s", out.String())
	}

	if code := run(ctx, []string{"redis", "--reverse"}, d, &out); code != exitOK {
		t.Fatalf("reverse exit %d", code)
	}
	if rdb.Exists(ctx, "kimlik:at:x").Val() != 1 || rdb.Exists(ctx, "auth:at:x").Val() != 0 {
		t.Error("reverse did not restore kimlik:at:x")
	}
	if ttl := rdb.TTL(ctx, "kimlik:at:x").Val(); ttl <= 590*time.Second {
		t.Errorf("reverse TTL = %v", ttl)
	}
}

func TestRenameMigrate_RedisDoesNotOverwrite(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer rdb.Close()
	ctx := context.Background()
	rdb.Set(ctx, "kimlik:at:x", "old", 0)
	rdb.Set(ctx, "auth:at:x", "new", 0)
	var out bytes.Buffer
	run(ctx, []string{"redis", "--dry-run"}, &deps{rdb: rdb}, &out)
	if !strings.Contains(out.String(), "would move 0, destination already exists 1") {
		t.Errorf("dry-run must report the conflict separately:\n%s", out.String())
	}
	out.Reset()
	run(ctx, []string{"redis"}, &deps{rdb: rdb}, &out)
	if rdb.Get(ctx, "auth:at:x").Val() != "new" || rdb.Get(ctx, "kimlik:at:x").Val() != "old" {
		t.Errorf("existing destination was overwritten:\n%s", out.String())
	}
}

// fakeStorage is an in-memory object store.
type fakeStorage struct {
	objs      map[string]int64
	deleted   []string
	copyCalls int
}

func (f *fakeStorage) Size(_ context.Context, k string) (int64, bool, error) {
	s, ok := f.objs[k]
	return s, ok, nil
}
func (f *fakeStorage) Copy(_ context.Context, src, dst string) error {
	f.copyCalls++
	f.objs[dst] = f.objs[src]
	return nil
}
func (f *fakeStorage) Delete(_ context.Context, k string) error {
	delete(f.objs, k)
	f.deleted = append(f.deleted, k)
	return nil
}
func (f *fakeStorage) List(_ context.Context, prefix string) ([]string, error) {
	var keys []string
	for k := range f.objs {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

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
	if err := social.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	// Other packages share this database and never write sosyal/ keys; rows
	// of earlier runs of these tests are removed so a run only sees its own.
	purge := func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM social.publications WHERE title = 'rename-migrate-test' OR master_key LIKE 'sosyal/%'`)
	}
	purge()
	t.Cleanup(purge)
	return pool
}

func slug() string { return strings.ReplaceAll(uuid.NewString(), "-", "")[:8] }

func insertPub(t *testing.T, pool *pgxpool.Pool, id, slug, master, preview string, stems string) {
	t.Helper()
	// The shared test database is also used by other packages: no TRUNCATE
	// here, rows are told apart by their random ids.
	var m, p any
	if master != "" {
		m = master
	}
	if preview != "" {
		p = preview
	}
	_, err := pool.Exec(context.Background(), `
		INSERT INTO social.publications (id, slug, owner_id, title, genre, bpm, key_tonic, key_mode, duration_sec,
			visibility, backing_enabled, comments_enabled, lyrics, structure, stem_list, preparation,
			master_key, preview_key, status)
		VALUES ($1,$2,$3,'rename-migrate-test','pop',120,'A','minor',60,'public',true,true,'{}','[]',$4::jsonb,'{}',$5,$6,'published')`,
		id, slug, uuid.NewString(), stems, m, p)
	if err != nil {
		t.Fatal(err)
	}
}

func readPub(t *testing.T, pool *pgxpool.Pool, id string) (master, preview string, stems []map[string]any) {
	t.Helper()
	var raw []byte
	if err := pool.QueryRow(context.Background(),
		`SELECT coalesce(master_key,''), coalesce(preview_key,''), stem_list FROM social.publications WHERE id=$1`, id).
		Scan(&master, &preview, &raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &stems); err != nil {
		t.Fatal(err)
	}
	return
}

func TestRenameMigrate_R2(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	id := uuid.NewString()
	insertPub(t, pool, id, slug(), "sosyal/"+id+"/master.wav", "sosyal/"+id+"/onizleme.mp3",
		`[{"id":"s1","instrument":"drums","duration":12.5,"objectKey":"sosyal/`+id+`/stems/s1.mp3"}]`)
	// A row already on social/ and one without files must be left alone.
	cur := uuid.NewString()
	insertPub(t, pool, cur, slug(), "social/"+cur+"/master.wav", "social/"+cur+"/preview.mp3", `[]`)
	insertPub(t, pool, uuid.NewString(), slug(), "", "", `[]`)

	st := &fakeStorage{objs: map[string]int64{
		"sosyal/" + id + "/master.wav":   1000,
		"sosyal/" + id + "/onizleme.mp3": 200,
		"sosyal/" + id + "/stems/s1.mp3": 300,
		"social/" + cur + "/master.wav":  5,
		"social/" + cur + "/preview.mp3": 6,
	}}

	var out bytes.Buffer
	if code := run(ctx, []string{"r2", "--dry-run"}, &deps{pool: pool, storage: st}, &out); code != exitOK {
		t.Fatalf("dry-run exit %d\n%s", code, out.String())
	}
	if st.copyCalls != 0 || len(st.deleted) != 0 {
		t.Fatal("dry-run touched storage")
	}
	if m, _, _ := readPub(t, pool, id); !strings.HasPrefix(m, "sosyal/") {
		t.Fatal("dry-run changed the row")
	}

	// --delete-old before the migration: the row is still on sosyal/, so
	// nothing may be deleted.
	out.Reset()
	if code := run(ctx, []string{"r2", "--delete-old"}, &deps{pool: pool, storage: st}, &out); code != exitFailure {
		t.Fatalf("delete-old on a legacy row: exit %d, want 1\n%s", code, out.String())
	}
	if len(st.deleted) != 0 {
		t.Fatalf("delete-old deleted %v from a row still on sosyal/", st.deleted)
	}

	out.Reset()
	if code := run(ctx, []string{"r2"}, &deps{pool: pool, storage: st}, &out); code != exitOK {
		t.Fatalf("exit %d\n%s", code, out.String())
	}
	master, preview, stems := readPub(t, pool, id)
	if master != "social/"+id+"/master.wav" || preview != "social/"+id+"/preview.mp3" {
		t.Errorf("keys = %q, %q", master, preview)
	}
	if len(stems) != 1 || stems[0]["objectKey"] != "social/"+id+"/stems/s1.mp3" || stems[0]["instrument"] != "drums" || stems[0]["duration"] != 12.5 {
		t.Errorf("stem_list = %v", stems)
	}
	for k, want := range map[string]int64{"social/" + id + "/master.wav": 1000, "social/" + id + "/preview.mp3": 200, "social/" + id + "/stems/s1.mp3": 300} {
		if st.objs[k] != want {
			t.Errorf("%s size = %d, want %d", k, st.objs[k], want)
		}
	}
	oldKeys := []string{"sosyal/" + id + "/master.wav", "sosyal/" + id + "/onizleme.mp3", "sosyal/" + id + "/stems/s1.mp3"}
	for _, k := range oldKeys {
		if _, ok := st.objs[k]; !ok {
			t.Errorf("r2 must keep the old object %s", k)
		}
	}
	if len(st.deleted) != 0 {
		t.Fatalf("r2 deleted %v", st.deleted)
	}

	copies := st.copyCalls
	out.Reset()
	if code := run(ctx, []string{"r2"}, &deps{pool: pool, storage: st}, &out); code != exitOK || st.copyCalls != copies {
		t.Fatalf("second run: exit %d, copies %d->%d\n%s", code, copies, st.copyCalls, out.String())
	}

	// delete-old: dry-run first, then for real, then idempotent.
	out.Reset()
	if code := run(ctx, []string{"r2", "--delete-old", "--dry-run"}, &deps{pool: pool, storage: st}, &out); code != exitOK || len(st.deleted) != 0 {
		t.Fatalf("delete-old dry-run: exit %d, deleted %v\n%s", code, st.deleted, out.String())
	}
	if !strings.Contains(out.String(), "would delete 3 object(s) under sosyal/") {
		t.Errorf("dry-run count:\n%s", out.String())
	}
	out.Reset()
	if code := run(ctx, []string{"r2", "--delete-old"}, &deps{pool: pool, storage: st}, &out); code != exitOK {
		t.Fatalf("delete-old exit %d\n%s", code, out.String())
	}
	for _, k := range oldKeys {
		if _, ok := st.objs[k]; ok {
			t.Errorf("old object %s still present after --delete-old", k)
		}
	}
	if st.objs["social/"+id+"/master.wav"] != 1000 {
		t.Error("new object lost")
	}
	dels := len(st.deleted)
	out.Reset()
	if code := run(ctx, []string{"r2", "--delete-old"}, &deps{pool: pool, storage: st}, &out); code != exitOK || len(st.deleted) != dels {
		t.Errorf("second delete-old not idempotent: exit %d\n%s", code, out.String())
	}
}

func TestRenameMigrate_R2ResumesAfterCrashAndMissingFails(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	// Crash after the row update: row is on social/, old objects remain.
	done := uuid.NewString()
	insertPub(t, pool, done, slug(), "social/"+done+"/master.wav", "social/"+done+"/preview.mp3", `[]`)
	// Crash after the copy: both copies exist, row still legacy.
	half := uuid.NewString()
	insertPub(t, pool, half, slug(), "sosyal/"+half+"/master.wav", "", `[]`)
	// Old object gone but the copy exists: already done.
	moved := uuid.NewString()
	insertPub(t, pool, moved, slug(), "sosyal/"+moved+"/master.wav", "", `[]`)
	// Live row with both objects missing: reported, exit 1.
	gone := uuid.NewString()
	insertPub(t, pool, gone, slug(), "sosyal/"+gone+"/master.wav", "", `[]`)

	st := &fakeStorage{objs: map[string]int64{
		"social/" + done + "/master.wav":   10,
		"social/" + done + "/preview.mp3":  20,
		"sosyal/" + done + "/master.wav":   10,
		"sosyal/" + done + "/onizleme.mp3": 20,
		"sosyal/" + half + "/master.wav":   30,
		"social/" + half + "/master.wav":   30,
		"social/" + moved + "/master.wav":  40,
	}}
	var out bytes.Buffer
	if code := run(ctx, []string{"r2"}, &deps{pool: pool, storage: st}, &out); code != exitFailure {
		t.Fatalf("exit %d, want 1\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "missing 1, failed 0") || !strings.Contains(out.String(), "is missing in R2, skipped") {
		t.Errorf("missing object not reported:\n%s", out.String())
	}
	if len(st.deleted) != 0 {
		t.Fatalf("r2 deleted %v", st.deleted)
	}
	for _, id := range []string{half, moved} {
		if m, _, _ := readPub(t, pool, id); m != "social/"+id+"/master.wav" {
			t.Errorf("row %s key = %q", id, m)
		}
	}
	if m, _, _ := readPub(t, pool, gone); m != "sosyal/"+gone+"/master.wav" {
		t.Errorf("row with missing objects was changed: %q", m)
	}

	// The live row still on sosyal/ blocks --delete-old, named in the output.
	out.Reset()
	if code := run(ctx, []string{"r2", "--delete-old"}, &deps{pool: pool, storage: st}, &out); code != exitFailure {
		t.Fatalf("delete-old with a live legacy row: exit %d, want 1\n%s", code, out.String())
	}
	if len(st.deleted) != 0 {
		t.Fatalf("delete-old deleted %v while blocked", st.deleted)
	}
	if !strings.Contains(out.String(), "blocking live publication "+gone) {
		t.Errorf("blocking row not named:\n%s", out.String())
	}
}

func TestRenameMigrate_R2SkipsDeletedAndDeleteOldSweepsPrefix(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()

	live := uuid.NewString()
	insertPub(t, pool, live, slug(), "sosyal/"+live+"/master.wav", "", `[]`)
	// Soft-deleted row whose objects were already removed: skipped, not missing.
	deleted := uuid.NewString()
	insertPub(t, pool, deleted, slug(), "sosyal/"+deleted+"/master.wav", "", `[]`)
	// Removed row with files cleaned: skipped as well.
	cleaned := uuid.NewString()
	insertPub(t, pool, cleaned, slug(), "sosyal/"+cleaned+"/master.wav", "", `[]`)
	// Soft-deleted row whose objects are still there: never copied.
	lingering := uuid.NewString()
	insertPub(t, pool, lingering, slug(), "sosyal/"+lingering+"/master.wav", "", `[]`)
	for id, set := range map[string]string{deleted: "deleted_at = now()", cleaned: "removed_at = now(), files_cleaned = true", lingering: "deleted_at = now()"} {
		if _, err := pool.Exec(ctx, `UPDATE social.publications SET `+set+` WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	orphan := uuid.NewString()
	st := &fakeStorage{objs: map[string]int64{
		"sosyal/" + live + "/master.wav":      50,
		"sosyal/" + lingering + "/master.wav": 60,
		"sosyal/" + orphan + "/master.wav":    70, // no row at all
		"sosyal/" + orphan + "/onizleme.mp3":  7,
	}}

	var out bytes.Buffer
	if code := run(ctx, []string{"r2"}, &deps{pool: pool, storage: st}, &out); code != exitOK {
		t.Fatalf("exit %d, want 0\n%s", code, out.String())
	}
	if !strings.Contains(out.String(), "migrated 1, already current 0, skipped (deleted) 3, missing 0") {
		t.Errorf("counts:\n%s", out.String())
	}
	if _, ok := st.objs["social/"+lingering+"/master.wav"]; ok {
		t.Error("deleted content was copied to social/")
	}

	out.Reset()
	if code := run(ctx, []string{"r2", "--delete-old", "--dry-run"}, &deps{pool: pool, storage: st}, &out); code != exitOK || len(st.deleted) != 0 {
		t.Fatalf("dry-run: exit %d, deleted %v\n%s", code, st.deleted, out.String())
	}
	if !strings.Contains(out.String(), "would delete 4 object(s) under sosyal/") {
		t.Errorf("dry-run count:\n%s", out.String())
	}
	out.Reset()
	if code := run(ctx, []string{"r2", "--delete-old"}, &deps{pool: pool, storage: st}, &out); code != exitOK {
		t.Fatalf("delete-old exit %d\n%s", code, out.String())
	}
	for k := range st.objs {
		if strings.HasPrefix(k, "sosyal/") {
			t.Errorf("%s left under sosyal/", k)
		}
	}
	if st.objs["social/"+live+"/master.wav"] != 50 {
		t.Error("live copy lost")
	}
}

func TestRenameMigrate_DeleteOldRefusesUnverifiedCopy(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	id := uuid.NewString()
	insertPub(t, pool, id, slug(), "social/"+id+"/master.wav", "", `[]`)
	// The row is on social/, but the copy is missing while the old object exists.
	st := &fakeStorage{objs: map[string]int64{"sosyal/" + id + "/master.wav": 10}}
	var out bytes.Buffer
	if code := run(ctx, []string{"r2", "--delete-old"}, &deps{pool: pool, storage: st}, &out); code != exitFailure || len(st.deleted) != 0 {
		t.Fatalf("exit %d, deleted %v\n%s", code, st.deleted, out.String())
	}
	if !strings.Contains(out.String(), "is missing while sosyal/"+id+"/master.wav exists") {
		t.Errorf("reason not reported:\n%s", out.String())
	}
}

func TestKeyMapping(t *testing.T) {
	cases := map[string]string{
		"sosyal/abc/master.wav":   "social/abc/master.wav",
		"sosyal/abc/onizleme.mp3": "social/abc/preview.mp3",
		"sosyal/abc/stems/s1.mp3": "social/abc/stems/s1.mp3",
		"stems/u/p/onizleme.mp3":  "stems/u/p/onizleme.mp3",
		"social/abc/preview.mp3":  "social/abc/preview.mp3",
	}
	for in, want := range cases {
		got, err := newKey(in)
		if err != nil || got != want {
			t.Errorf("newKey(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	if _, err := newKey("sosyal/abc/../x"); err == nil {
		t.Error("newKey accepted a bad segment")
	}
	if oldKey("social/abc/preview.mp3") != "sosyal/abc/onizleme.mp3" || oldKey("social/abc/stems/s1.mp3") != "sosyal/abc/stems/s1.mp3" || oldKey("stems/u/x.mp3") != "stems/u/x.mp3" {
		t.Error("oldKey")
	}
}
