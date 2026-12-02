package social

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/makeasinger/api/internal/client"
)

type modEnv struct {
	pool  *pgxpool.Pool
	store *PostgresStore
	mod   *Moderation
	owner string
}

func newModEnv(t *testing.T) *modEnv {
	t.Helper()
	pool := testPool(t)
	store := NewPostgresStore(pool)
	owner := uuid.NewString()
	testInsertProfile(t, store, owner, "owner")
	return &modEnv{pool: pool, store: store, mod: NewModeration(store, nil, nil), owner: owner}
}

// report files one open report on the target from a fresh reporter.
func (e *modEnv) report(t *testing.T, kind, target, publicationID string) {
	t.Helper()
	testInsertReport(t, e.pool, uuid.NewString(), kind, target, publicationID, "spam", time.Now())
}

func (e *modEnv) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *modEnv) logCount(t *testing.T, action string) int {
	return e.count(t, `SELECT count(*) FROM sosyal.moderasyon_kaydi WHERE eylem = $1`, action)
}

func (e *modEnv) comment(t *testing.T, pub string, deleted bool) string {
	t.Helper()
	id := uuid.NewString()
	var deletedAt any
	if deleted {
		deletedAt = time.Now()
	}
	if _, err := e.pool.Exec(context.Background(),
		`INSERT INTO sosyal.yorum (id, yayin_id, yazar_id, metin, silinme) VALUES ($1, $2, $3, 'metin', $4)`,
		id, pub, e.owner, deletedAt); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestModeration_RemovePublication_ClosesGroupAndLogs(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	pub := testInsertPublication(t, e.pool, testPublication{OwnerID: e.owner})
	e.report(t, TargetPublication, pub, pub)
	e.report(t, TargetPublication, pub, pub)

	if err := e.mod.RemoveTarget(ctx, "admin@x.y", TargetPublication, pub, "inappropriate"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM sosyal.yayin WHERE id = $1 AND kaldirilma IS NOT NULL`, pub); n != 1 {
		t.Fatal("publication must be marked removed")
	}
	if n := e.count(t, `SELECT count(*) FROM sosyal.sikayet WHERE hedef_id = $1 AND durum = 'kapali' AND sonuc = 'kaldirildi' AND kapatan = 'admin@x.y' AND kapanma IS NOT NULL`, pub); n != 2 {
		t.Fatalf("closed rows = %d, want 2", n)
	}
	var admin, action, note, kind, target, owner string
	if err := e.pool.QueryRow(ctx, `SELECT admin_eposta, eylem, "not", hedef_turu, hedef_id::text, hedef_kullanici_id::text FROM sosyal.moderasyon_kaydi`).
		Scan(&admin, &action, &note, &kind, &target, &owner); err != nil {
		t.Fatalf("exactly one log row expected: %v", err)
	}
	if admin != "admin@x.y" || action != "kaldir" || note != "inappropriate" || kind != "publication" || target != pub || owner != e.owner {
		t.Fatalf("log = %v %v %v %v %v %v", admin, action, note, kind, target, owner)
	}
	if open, _ := e.store.CountOpenReportGroups(ctx); open != 0 {
		t.Fatal("group must be closed")
	}
}

func TestModeration_RemoveComment_ClosesGroupAndLogs(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	pub := testInsertPublication(t, e.pool, testPublication{OwnerID: e.owner})
	c := e.comment(t, pub, false)
	e.report(t, TargetComment, c, pub)
	if err := e.mod.RemoveTarget(ctx, "a@b.c", TargetComment, c, ""); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM sosyal.yorum WHERE id = $1 AND kaldirilma IS NOT NULL`, c); n != 1 {
		t.Fatal("comment must be marked removed")
	}
	if n := e.count(t, `SELECT count(*) FROM sosyal.sikayet WHERE hedef_id = $1 AND durum = 'kapali' AND sonuc = 'kaldirildi'`, c); n != 1 {
		t.Fatal("report must be closed")
	}
	if e.logCount(t, "kaldir") != 1 {
		t.Fatal("one log row expected")
	}
	if err := e.mod.RemoveTarget(ctx, "a@b.c", TargetProfile, e.owner, ""); !errors.Is(err, ErrValidation) {
		t.Fatalf("profile remove = %v, want ErrValidation", err)
	}
}

func TestModeration_Dismiss_KeepsContent(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	pub := testInsertPublication(t, e.pool, testPublication{OwnerID: e.owner})
	e.report(t, TargetPublication, pub, pub)
	if err := e.mod.Dismiss(ctx, "a@b.c", TargetPublication, pub, "yok"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM sosyal.yayin WHERE id = $1 AND kaldirilma IS NULL`, pub); n != 1 {
		t.Fatal("content must stay")
	}
	if n := e.count(t, `SELECT count(*) FROM sosyal.sikayet WHERE hedef_id = $1 AND sonuc = 'asilsiz'`, pub); n != 1 {
		t.Fatal("report must be closed as asilsiz")
	}
	if e.logCount(t, "dismissed") != 1 {
		t.Fatal("one log row expected")
	}
	if err := e.mod.Dismiss(ctx, "a@b.c", TargetPublication, pub, ""); !errors.Is(err, ErrNoOpenReports) {
		t.Fatalf("second dismiss = %v", err)
	}
}

func TestModeration_SecondActionOnClosedGroup_Conflict(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	pub := testInsertPublication(t, e.pool, testPublication{OwnerID: e.owner})
	e.report(t, TargetPublication, pub, pub)

	start := make(chan struct{})
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = e.mod.RemoveTarget(ctx, "admin@x.y", TargetPublication, pub, "")
		}()
	}
	close(start)
	wg.Wait()
	nilCount, conflicts := 0, 0
	for _, err := range errs {
		switch {
		case err == nil:
			nilCount++
		case errors.Is(err, ErrNoOpenReports):
			conflicts++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if nilCount != 1 || conflicts != 1 {
		t.Fatalf("errs = %v", errs)
	}
	if n := e.logCount(t, "kaldir"); n != 1 {
		t.Fatalf("log rows = %d, want 1", n)
	}
}

func TestModeration_RemoveDeletedTarget_Conflict(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	pub := testInsertPublication(t, e.pool, testPublication{OwnerID: e.owner})
	c := e.comment(t, pub, true)
	e.report(t, TargetComment, c, pub)
	if err := e.mod.RemoveTarget(ctx, "a@b.c", TargetComment, c, ""); !errors.Is(err, ErrTargetDeleted) {
		t.Fatalf("remove = %v, want ErrTargetDeleted", err)
	}
	if n := e.count(t, `SELECT count(*) FROM sosyal.sikayet WHERE hedef_id = $1 AND durum = 'acik'`, c); n != 1 {
		t.Fatal("rows must stay open after a failed action")
	}
	if e.count(t, `SELECT count(*) FROM sosyal.moderasyon_kaydi`) != 0 {
		t.Fatal("a failed action writes no log")
	}
	if err := e.mod.CloseDeletedTarget(ctx, "a@b.c", TargetComment, c, "silinmis"); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, `SELECT count(*) FROM sosyal.sikayet WHERE hedef_id = $1 AND durum = 'kapali' AND sonuc = 'hedef_silindi'`, c); n != 1 {
		t.Fatal("report must close as hedef_silindi")
	}
	if e.logCount(t, "kapat") != 1 {
		t.Fatal("one kapat row expected")
	}
}

func TestModeration_CloseOnPresentTarget_Conflict(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	pub := testInsertPublication(t, e.pool, testPublication{OwnerID: e.owner})
	e.report(t, TargetPublication, pub, pub)
	if err := e.mod.CloseDeletedTarget(ctx, "a@b.c", TargetPublication, pub, ""); !errors.Is(err, ErrTargetPresent) {
		t.Fatalf("close = %v, want ErrTargetPresent", err)
	}
	if n := e.count(t, `SELECT count(*) FROM sosyal.sikayet WHERE hedef_id = $1 AND durum = 'acik'`, pub); n != 1 {
		t.Fatal("report must stay open")
	}
}

var resetName = regexp.MustCompile(`^kullanici_[0-9a-f]{6}$`)

func TestModeration_CleanProfile_ResetUsername(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE sosyal.profil SET bio = 'kotu bio', gorunen_ad = 'Kotu Ad' WHERE kullanici_id = $1`, e.owner); err != nil {
		t.Fatal(err)
	}
	e.report(t, TargetProfile, e.owner, "")
	if err := e.mod.CleanProfile(ctx, "a@b.c", e.owner, true, "temizlik"); err != nil {
		t.Fatal(err)
	}
	var username, display, bio string
	if err := e.pool.QueryRow(ctx, `SELECT kullanici_adi, gorunen_ad, bio FROM sosyal.profil WHERE kullanici_id = $1`, e.owner).Scan(&username, &display, &bio); err != nil {
		t.Fatal(err)
	}
	if !ValidUsername(username) {
		t.Fatalf("reset username %q is not a valid username", username)
	}
	if !resetName.MatchString(username) || display != username || bio != "" {
		t.Fatalf("profile = %q %q %q", username, display, bio)
	}
	// the old name is free again
	other := uuid.NewString()
	testInsertProfile(t, e.store, other, "owner")
	if n := e.count(t, `SELECT count(*) FROM sosyal.sikayet WHERE hedef_id = $1 AND durum = 'kapali' AND sonuc = 'kaldirildi'`, e.owner); n != 1 {
		t.Fatal("profile report must close")
	}
	if e.count(t, `SELECT count(*) FROM sosyal.moderasyon_kaydi WHERE eylem IN ('profil_temizle','kullanici_adi_sifirla') AND "not" = 'temizlik' AND hedef_turu = 'profil' AND hedef_id = $1 AND hedef_kullanici_id = $1`, e.owner) != 2 {
		t.Fatal("two log rows with the note expected")
	}
}

func TestModeration_CleanProfile_KeepUsername(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	if _, err := e.pool.Exec(ctx, `UPDATE sosyal.profil SET bio = 'x', gorunen_ad = 'Kotu' WHERE kullanici_id = $1`, e.owner); err != nil {
		t.Fatal(err)
	}
	e.report(t, TargetProfile, e.owner, "")
	if err := e.mod.CleanProfile(ctx, "a@b.c", e.owner, false, ""); err != nil {
		t.Fatal(err)
	}
	var username, display, bio string
	_ = e.pool.QueryRow(ctx, `SELECT kullanici_adi, gorunen_ad, bio FROM sosyal.profil WHERE kullanici_id = $1`, e.owner).Scan(&username, &display, &bio)
	if username != "owner" || display != "owner" || bio != "" {
		t.Fatalf("profile = %q %q %q", username, display, bio)
	}
	if e.logCount(t, "profil_temizle") != 1 || e.logCount(t, "kullanici_adi_sifirla") != 0 {
		t.Fatal("only profil_temizle expected")
	}
}

func TestModeration_CleanProfile_UsernameResetRetriesOnCollision(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	testInsertProfile(t, e.store, uuid.NewString(), "kullanici_aaaaaa")
	testInsertProfile(t, e.store, uuid.NewString(), "kullanici_bbbbbb")
	e.report(t, TargetProfile, e.owner, "")
	candidates := []string{"aaaaaa", "bbbbbb", "cccccc"}
	e.mod.randHex = func() string { c := candidates[0]; candidates = candidates[1:]; return c }
	if err := e.mod.CleanProfile(ctx, "a@b.c", e.owner, true, ""); err != nil {
		t.Fatal(err)
	}
	var username string
	_ = e.pool.QueryRow(ctx, `SELECT kullanici_adi FROM sosyal.profil WHERE kullanici_id = $1`, e.owner).Scan(&username)
	if username != "kullanici_cccccc" {
		t.Fatalf("username = %q", username)
	}
	if e.logCount(t, "kullanici_adi_sifirla") != 1 {
		t.Fatal("one reset row expected")
	}

	// five collisions in a row give up and change nothing
	e2 := newModEnv(t)
	for _, n := range []string{"aaaaaa", "bbbbbb", "cccccc", "dddddd", "eeeeee"} {
		testInsertProfile(t, e2.store, uuid.NewString(), "kullanici_"+n)
	}
	e2.report(t, TargetProfile, e2.owner, "")
	names := []string{"aaaaaa", "bbbbbb", "cccccc", "dddddd", "eeeeee", "ffffff"}
	e2.mod.randHex = func() string { c := names[0]; names = names[1:]; return c }
	if err := e2.mod.CleanProfile(ctx, "a@b.c", e2.owner, true, ""); err == nil {
		t.Fatal("expected an error after 5 collisions")
	}
	if e2.count(t, `SELECT count(*) FROM sosyal.sikayet WHERE durum = 'acik'`) != 1 {
		t.Fatal("report must stay open")
	}
}

func TestModeration_SuspendIdempotent(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	if err := e.mod.Suspend(ctx, "a@b.c", e.owner, "spam"); err != nil {
		t.Fatal(err)
	}
	if err := e.mod.Suspend(ctx, "a@b.c", e.owner, "again"); err != nil {
		t.Fatal(err)
	}
	if e.logCount(t, "askiya_al") != 1 {
		t.Fatal("second suspend must not write a log")
	}
	if ok, _ := e.store.IsSuspended(ctx, e.owner); !ok {
		t.Fatal("must be suspended")
	}
	if err := e.mod.Unsuspend(ctx, "a@b.c", e.owner, ""); err != nil {
		t.Fatal(err)
	}
	if err := e.mod.Unsuspend(ctx, "a@b.c", e.owner, ""); err != nil {
		t.Fatal(err)
	}
	if e.logCount(t, "askidan_cikar") != 1 {
		t.Fatal("second unsuspend must not write a log")
	}
	if ok, _ := e.store.IsSuspended(ctx, e.owner); ok {
		t.Fatal("must not be suspended")
	}
}

func TestModeration_UserModeration_Shape(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	pub := testInsertPublication(t, e.pool, testPublication{OwnerID: e.owner})
	e.report(t, TargetPublication, pub, pub)
	if err := e.mod.Suspend(ctx, "s@x.y", e.owner, "reason"); err != nil {
		t.Fatal(err)
	}
	if err := e.mod.RemoveTarget(ctx, "r@x.y", TargetPublication, pub, "removed"); err != nil {
		t.Fatal(err)
	}
	um, err := e.mod.UserModeration(ctx, e.owner)
	if err != nil {
		t.Fatal(err)
	}
	if um.Suspended == nil || um.Suspended.By != "s@x.y" || um.Suspended.Note != "reason" || um.Suspended.Since.IsZero() {
		t.Fatalf("suspended = %+v", um.Suspended)
	}
	if um.Profile == nil || um.Profile.Username != "owner" || um.ReportsReceived != 1 || um.Removals != 1 {
		t.Fatalf("um = %+v", um)
	}
	if len(um.Log) != 2 || um.Log[0].Action != "kaldir" || um.Log[0].By != "r@x.y" || um.Log[0].Note != "removed" ||
		um.Log[0].TargetType == nil || *um.Log[0].TargetType != "publication" || um.Log[0].TargetID == nil || *um.Log[0].TargetID != pub ||
		um.Log[1].Action != "askiya_al" || um.Log[1].TargetType != nil {
		t.Fatalf("log = %+v", um.Log)
	}
	// at most 50, newest first
	for i := 0; i < 55; i++ {
		if _, err := e.pool.Exec(ctx, `INSERT INTO sosyal.moderasyon_kaydi (id, admin_eposta, eylem, hedef_kullanici_id) VALUES (gen_random_uuid(), 'x@y.z', 'askiya_al', $1)`, e.owner); err != nil {
			t.Fatal(err)
		}
	}
	if um, _ = e.mod.UserModeration(ctx, e.owner); len(um.Log) != 50 {
		t.Fatalf("log length = %d, want 50", len(um.Log))
	}
	if _, err := e.mod.UserModeration(ctx, "not-a-uuid"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("malformed id = %v, want ErrNotFound", err)
	}
}

func TestModeration_UserModeration_EmptyForUnknownUser(t *testing.T) {
	e := newModEnv(t)
	um, err := e.mod.UserModeration(context.Background(), uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if um.Suspended != nil || um.Profile != nil || um.ReportsReceived != 0 || um.Removals != 0 || um.Log == nil || len(um.Log) != 0 {
		t.Fatalf("um = %+v", um)
	}
	b, _ := json.Marshal(um)
	if !strings.Contains(string(b), `"log":[]`) || !strings.Contains(string(b), `"suspended":null`) || !strings.Contains(string(b), `"profile":null`) {
		t.Fatalf("json = %s", b)
	}
}

func TestModeration_NoteTooLong(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	pub := testInsertPublication(t, e.pool, testPublication{OwnerID: e.owner})
	e.report(t, TargetPublication, pub, pub)
	long := strings.Repeat("ş", 501)
	if err := e.mod.RemoveTarget(ctx, "a@b.c", TargetPublication, pub, long); !errors.Is(err, ErrValidation) {
		t.Fatalf("remove = %v", err)
	}
	if err := e.mod.Suspend(ctx, "a@b.c", e.owner, long); !errors.Is(err, ErrValidation) {
		t.Fatalf("suspend = %v", err)
	}
	if err := e.mod.RemoveTarget(ctx, "a@b.c", TargetPublication, pub, strings.Repeat("ş", 500)); err != nil {
		t.Fatalf("500 runes must pass: %v", err)
	}
}

type signFake struct {
	client.StorageClient
	key    string
	expiry time.Duration
}

func (f *signFake) GetSignedURL(_ context.Context, key string, expiry time.Duration) (string, error) {
	f.key, f.expiry = key, expiry
	return "https://signed.example/" + key, nil
}

func TestModeration_ReportDetail_SignsAudio(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	pub := testInsertPublication(t, e.pool, testPublication{OwnerID: e.owner})
	if _, err := e.pool.Exec(ctx, `UPDATE sosyal.yayin SET master_anahtari = 'masters/u/p/m.wav' WHERE id = $1`, pub); err != nil {
		t.Fatal(err)
	}
	e.report(t, TargetPublication, pub, pub)

	fake := &signFake{}
	mod := NewModeration(e.store, fake, nil)
	d, err := mod.ReportDetail(ctx, TargetPublication, pub)
	if err != nil {
		t.Fatal(err)
	}
	if d.Publication == nil || d.Publication.AudioURL == nil || *d.Publication.AudioURL != "https://signed.example/masters/u/p/m.wav" ||
		fake.expiry != time.Hour {
		t.Fatalf("detail = %+v expiry=%v", d.Publication, fake.expiry)
	}
	// storage nil -> null
	if d, _ = e.mod.ReportDetail(ctx, TargetPublication, pub); d.Publication.AudioURL != nil {
		t.Fatal("nil storage must give a null audioUrl")
	}
	// cleaned files -> null
	if _, err := e.pool.Exec(ctx, `UPDATE sosyal.yayin SET dosya_temizlendi = true WHERE id = $1`, pub); err != nil {
		t.Fatal(err)
	}
	if d, _ = mod.ReportDetail(ctx, TargetPublication, pub); d.Publication.AudioURL != nil {
		t.Fatal("cleaned files must give a null audioUrl")
	}
	if _, err := mod.ReportDetail(ctx, TargetPublication, uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown = %v", err)
	}
}

func TestModeration_Groups_OpenCountAlwaysSet(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	pub := testInsertPublication(t, e.pool, testPublication{OwnerID: e.owner})
	e.report(t, TargetPublication, pub, pub)
	page, err := e.mod.Groups(ctx, "closed", "")
	if err != nil || page.OpenCount != 1 || len(page.Groups) != 0 || page.NextCursor != nil {
		t.Fatalf("closed page = %+v %v", page, err)
	}
	page, err = e.mod.Groups(ctx, "open", "")
	if err != nil || page.OpenCount != 1 || len(page.Groups) != 1 {
		t.Fatalf("open page = %+v %v", page, err)
	}
	if _, err := e.mod.Groups(ctx, "bogus", ""); !errors.Is(err, ErrValidation) {
		t.Fatalf("bad status = %v", err)
	}
}

func TestModeration_UserModeration_NullAdminEmailSuspension(t *testing.T) {
	e := newModEnv(t)
	ctx := context.Background()
	testExec(t, e.pool, `INSERT INTO sosyal.askiya_alma (kullanici_id) VALUES ($1)`, e.owner)
	um, err := e.mod.UserModeration(ctx, e.owner)
	if err != nil {
		t.Fatalf("hand-inserted suspension: %v", err)
	}
	if um.Suspended == nil || um.Suspended.By != "" {
		t.Fatalf("suspended = %+v", um.Suspended)
	}
}
