package social

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// testInsertReport writes one report row at the given time. publicationID is
// empty for a profile target.
func testInsertReport(t *testing.T, pool *pgxpool.Pool, reporter, kind, target, publicationID, reason string, at time.Time) {
	t.Helper()
	var pub any
	if publicationID != "" {
		pub = publicationID
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO social.reports (id, reporter_id, target_type, target_id, publication_id, reason, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, uuid.NewString(), reporter, kind, target, pub, reason, at); err != nil {
		t.Fatalf("could not add the report: %v", err)
	}
}

func TestReportGroups_GroupsAndOrders(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	owner, r1, r2, r3 := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	testInsertProfile(t, store, owner, "owner")
	testInsertProfile(t, store, r1, "bildiren1")
	pub := testInsertPublication(t, pool, testPublication{OwnerID: owner, Title: "Gece"})
	long := strings.Repeat("ş", 130)
	comment := uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO social.comments (id, publication_id, author_id, text) VALUES ($1, $2, $3, $4)`,
		comment, pub, owner, long); err != nil {
		t.Fatal(err)
	}
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	testInsertReport(t, pool, r1, TargetPublication, pub, pub, "spam", base)
	testInsertReport(t, pool, r2, TargetComment, comment, pub, "harassment", base.Add(time.Minute))
	testInsertReport(t, pool, r3, TargetComment, comment, pub, "harassment", base.Add(2*time.Minute))

	groups, err := store.ListOpenReportGroups(ctx, nil, 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %+v, want 2", groups)
	}
	c, p := groups[0], groups[1] // the comment group has the later last report
	if c.TargetType != "comment" || c.TargetID != comment || c.Count != 2 || c.Reasons["harassment"] != 2 ||
		len([]rune(c.Preview)) != 120 || c.OwnerUserID != owner || c.OwnerUsername == nil || *c.OwnerUsername != "owner" ||
		!c.FirstAt.Equal(base.Add(time.Minute)) || !c.LastAt.Equal(base.Add(2*time.Minute)) || c.TargetDeleted || c.ClosedAt != nil {
		t.Fatalf("comment group = %+v", c)
	}
	if p.TargetType != "publication" || p.Count != 1 || p.Reasons["spam"] != 1 || p.Preview != "Gece" {
		t.Fatalf("publication group = %+v", p)
	}
	if n, err := store.CountOpenReportGroups(ctx); err != nil || n != 2 {
		t.Fatalf("CountOpenReportGroups = %d, %v", n, err)
	}

	// Paging: the cursor is the last group's (lastAt, target id).
	first, err := store.ListOpenReportGroups(ctx, nil, 1)
	if err != nil || len(first) != 1 || first[0].TargetID != comment {
		t.Fatalf("first page = %+v, %v", first, err)
	}
	next, err := store.ListOpenReportGroups(ctx, &TimeCursor{T: first[0].LastAt, ID: first[0].TargetID}, 1)
	if err != nil || len(next) != 1 || next[0].TargetID != pub {
		t.Fatalf("second page = %+v, %v", next, err)
	}

	detail, err := store.GetReportDetail(ctx, TargetComment, comment)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Comment == nil || detail.Comment.Text != long || detail.Comment.PublicationTitle != "Gece" ||
		len(detail.Reports) != 2 || detail.Reports[0].ReporterUserID != r2 || detail.Reports[0].ReporterUsername != nil {
		t.Fatalf("detail = %+v", detail)
	}
	// Owner statistics: 3 reports on the owner's content; one removal record
	// counts, a suspension record does not.
	for _, action := range []string{"remove", "suspend"} {
		if _, err := pool.Exec(ctx, `INSERT INTO social.moderation_log (id, admin_email, action, target_user_id)
			VALUES ($1, 'a@b.c', $2, $3)`, uuid.NewString(), action, owner); err != nil {
			t.Fatal(err)
		}
	}
	detail, err = store.GetReportDetail(ctx, TargetPublication, pub)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Owner.ReportsReceived != 3 || detail.Owner.Removals != 1 || detail.Owner.Suspended || detail.Publication == nil ||
		detail.Publication.Title != "Gece" {
		t.Fatalf("owner = %+v, publication = %+v", detail.Owner, detail.Publication)
	}
	if _, err := store.GetReportDetail(ctx, TargetProfile, uuid.NewString()); err != ErrNotFound {
		t.Fatalf("no rows: %v, want ErrNotFound", err)
	}
}

func TestReportGroups_ProfileGroup(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	target, reporter := uuid.NewString(), uuid.NewString()
	if _, err := store.UpsertProfile(ctx, ProfileRecord{UserID: target, Username: "mehmet_k", DisplayName: "Mehmet Kaya", Bio: "Müzik."}); err != nil {
		t.Fatal(err)
	}
	testInsertReport(t, pool, reporter, TargetProfile, target, "", "inappropriate", time.Now())
	detail, err := store.GetReportDetail(ctx, TargetProfile, target)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Group.Preview != "@mehmet_k · Mehmet Kaya" || detail.Group.OwnerUserID != target || detail.Group.TargetDeleted ||
		detail.Profile == nil || detail.Profile.Bio != "Müzik." {
		t.Fatalf("detail = %+v", detail)
	}
	// The profile row goes: the group stays, flagged deleted.
	if _, err := pool.Exec(ctx, `DELETE FROM social.profiles WHERE user_id = $1`, target); err != nil {
		t.Fatal(err)
	}
	groups, err := store.ListOpenReportGroups(ctx, nil, 30)
	if err != nil || len(groups) != 1 || !groups[0].TargetDeleted || groups[0].OwnerUsername != nil {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
}

func TestReportGroups_DeletedTargetStaysOpen(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	owner, reporter := uuid.NewString(), uuid.NewString()
	pub := testInsertPublication(t, pool, testPublication{OwnerID: owner, Title: "Silinen"})
	comment := testInsertComment(t, pool, "", pub, owner, nil, time.Now())
	testInsertReport(t, pool, reporter, TargetPublication, pub, pub, "copyright", time.Now())
	testInsertReport(t, pool, reporter, TargetComment, comment, pub, "harassment", time.Now())
	if _, err := pool.Exec(ctx, `UPDATE social.comments SET deleted_at = now() WHERE id = $1`, comment); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE social.publications SET deleted_at = now() WHERE id = $1`, pub); err != nil {
		t.Fatal(err)
	}
	groups, err := store.ListOpenReportGroups(ctx, nil, 30)
	if err != nil || len(groups) != 2 {
		t.Fatalf("groups = %+v, %v", groups, err)
	}
	for _, g := range groups {
		if !g.TargetDeleted || g.ClosedAt != nil {
			t.Fatalf("group %+v, want open with targetDeleted", g)
		}
	}
	detail, err := store.GetReportDetail(ctx, TargetComment, comment)
	if err != nil || detail.Comment == nil || detail.Comment.Text != "text" || !detail.Comment.Deleted {
		t.Fatalf("comment detail = %+v, %v", detail, err)
	}
	detail, err = store.GetReportDetail(ctx, TargetPublication, pub)
	if err != nil || detail.Publication == nil || detail.Publication.Title != "Silinen" || !detail.Publication.Deleted {
		t.Fatalf("publication detail = %+v, %v", detail, err)
	}
}

func TestReportGroups_ClosedLast30Days(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	owner, reporter := uuid.NewString(), uuid.NewString()
	recent := testInsertPublication(t, pool, testPublication{OwnerID: owner, Title: "Yeni"})
	old := testInsertPublication(t, pool, testPublication{OwnerID: owner, Title: "Eski"})
	testInsertReport(t, pool, reporter, TargetPublication, recent, recent, "spam", time.Now().Add(-48*time.Hour))
	testInsertReport(t, pool, reporter, TargetPublication, old, old, "spam", time.Now().Add(-40*24*time.Hour))
	closeAt := func(id string, at time.Time) {
		if _, err := pool.Exec(ctx, `UPDATE social.reports SET status = 'closed', result = 'removed', closed_by = 'a@b.c', closed_at = $2
			WHERE target_id = $1`, id, at); err != nil {
			t.Fatal(err)
		}
	}
	closeAt(recent, time.Now().Add(-24*time.Hour))
	closeAt(old, time.Now().Add(-31*24*time.Hour))

	since := time.Now().Add(-30 * 24 * time.Hour)
	groups, err := store.ListClosedReportGroups(ctx, since, nil, 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].TargetID != recent || groups[0].Result != ReportResultRemoved || groups[0].ClosedAt == nil {
		t.Fatalf("closed groups = %+v, want only the recent one", groups)
	}
	if open, err := store.ListOpenReportGroups(ctx, nil, 30); err != nil || len(open) != 0 {
		t.Fatalf("open = %+v, %v", open, err)
	}
	// A closed group still has a detail (the latest closed batch).
	detail, err := store.GetReportDetail(ctx, TargetPublication, old)
	if err != nil || detail.Group.ClosedAt == nil || len(detail.Reports) != 1 {
		t.Fatalf("closed detail = %+v, %v", detail, err)
	}
}

func TestReportDetail_AudioKeyNullOnceFilesAreGone(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	owner, reporter := uuid.NewString(), uuid.NewString()
	for name, age := range map[string]time.Duration{"old": 25 * time.Hour, "recent": time.Hour} {
		pub := testInsertPublication(t, pool, testPublication{OwnerID: owner, Title: name})
		if _, err := pool.Exec(ctx, `UPDATE social.publications SET master_key = 'masters/k.wav', deleted_at = $2 WHERE id = $1`,
			pub, time.Now().Add(-age)); err != nil {
			t.Fatal(err)
		}
		testInsertReport(t, pool, reporter, TargetPublication, pub, pub, "copyright", time.Now())
		detail, err := store.GetReportDetail(ctx, TargetPublication, pub)
		if err != nil || detail.Publication == nil {
			t.Fatalf("%s: %+v, %v", name, detail, err)
		}
		if gone := detail.Publication.AudioKey == nil; gone != (name == "old") {
			t.Fatalf("%s: audio key nil = %v", name, gone)
		}
	}
}
