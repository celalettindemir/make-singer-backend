package social

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPostgresStore_DuplicateReportCreatesNoRow(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	owner, reporter := uuid.NewString(), uuid.NewString()
	pub := testInsertPublication(t, pool, testPublication{OwnerID: owner, Status: "preparing"})
	comment := testInsertComment(t, pool, "", pub, owner, nil, time.Now())

	newReport := func(kind, target, reason string) ReportInsert {
		return ReportInsert{ID: uuid.NewString(), ReporterID: reporter, TargetType: kind, TargetID: target, PublicationID: pub, Reason: reason}
	}
	for _, s := range []ReportInsert{
		newReport(TargetPublication, pub, "spam"),
		newReport(TargetPublication, pub, "copyright"), // duplicate: the first record stays
		newReport(TargetComment, comment, "harassment"),
	} {
		if err := store.InsertReport(ctx, s); err != nil {
			t.Fatalf("InsertReport: %v", err)
		}
	}
	var n int
	var reason string
	if err := pool.QueryRow(ctx, `SELECT count(*), min(reason) FILTER (WHERE target_type = 'publication')
		FROM social.reports WHERE reporter_id = $1 AND publication_id = $2`, reporter, pub).Scan(&n, &reason); err != nil {
		t.Fatal(err)
	}
	if n != 2 || reason != "spam" {
		t.Fatalf("row count %d, publication reason %q; want 2 and first reason spam", n, reason)
	}

	// When a publication is permanently deleted, its reports go by cascade.
	if err := store.RemovePublication(ctx, pub); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM social.reports WHERE reporter_id = $1`, reporter).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d reports after cascade, %v", n, err)
	}
}
