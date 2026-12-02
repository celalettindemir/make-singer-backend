package social

import (
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestService_ReportPublicationAndComment(t *testing.T) {
	store := commentStore()
	store.commentRecords[comment1] = &CommentRecord{ID: comment1, PublicationID: pubX, AuthorID: userB, PublicationOwnerID: userB}
	s, _ := newTestService(store)
	ctx := context.Background()

	if err := s.Report(ctx, userC, ReportInput{TargetType: "publication", TargetID: strings.ToUpper(pubX), Reason: "spam"}); err != nil {
		t.Fatalf("publication report: %v", err)
	}
	if err := s.Report(ctx, userC, ReportInput{TargetType: "comment", TargetID: comment1, Reason: "harassment", Description: "  kaba  "}); err != nil {
		t.Fatalf("comment report: %v", err)
	}
	if len(store.reports) != 2 {
		t.Fatalf("reports = %+v", store.reports)
	}
	pub, c := store.reports[0], store.reports[1]
	if pub.ReporterID != userC || pub.TargetID != pubX || pub.PublicationID != pubX || pub.Reason != "spam" || pub.ID == "" {
		t.Fatalf("publication report = %+v", pub)
	}
	if c.TargetType != "comment" || c.TargetID != comment1 || c.PublicationID != pubX || c.Description != "kaba" {
		t.Fatalf("comment report = %+v", c)
	}
}

func TestService_ReportErrors(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(store *fakeStore)
		input ReportInput
		want  error
	}{
		{"unknown target type", nil, ReportInput{TargetType: "kullanici", TargetID: pubX, Reason: "spam"}, ErrValidation},
		{"unknown reason", nil, ReportInput{TargetType: "publication", TargetID: pubX, Reason: "kotu"}, ErrValidation},
		{"long description", nil, ReportInput{TargetType: "publication", TargetID: pubX, Reason: "other", Description: strings.Repeat("a", 301)}, ErrValidation},
		{"description containing NUL", nil, ReportInput{TargetType: "publication", TargetID: pubX, Reason: "other", Description: "kaba\x00"}, ErrValidation},
		{"malformed identity", nil, ReportInput{TargetType: "publication", TargetID: "x", Reason: "spam"}, ErrNotFound},
		{"missing publication", nil, ReportInput{TargetType: "publication", TargetID: pubY, Reason: "spam"}, ErrNotFound},
		{"invisible publication", func(store *fakeStore) { store.publications[pubX].Visibility = VisibilityFollowers },
			ReportInput{TargetType: "publication", TargetID: pubX, Reason: "spam"}, ErrNotFound},
		{"missing comment", nil, ReportInput{TargetType: "comment", TargetID: commentC, Reason: "spam"}, ErrNotFound},
		{"deleted comment", func(store *fakeStore) {
			store.commentRecords[comment1] = &CommentRecord{ID: comment1, PublicationID: pubX, Deleted: true}
		}, ReportInput{TargetType: "comment", TargetID: comment1, Reason: "spam"}, ErrNotFound},
		{"comment of an invisible publication", func(store *fakeStore) {
			store.commentRecords[comment1] = &CommentRecord{ID: comment1, PublicationID: pubX}
			store.publications[pubX].Deleted = true
		}, ReportInput{TargetType: "comment", TargetID: comment1, Reason: "spam"}, ErrNotFound},
		{"comment of a hidden (followers) publication", func(store *fakeStore) {
			store.commentRecords[comment1] = &CommentRecord{ID: comment1, PublicationID: pubX, AuthorID: userB, PublicationOwnerID: userB}
			store.publications[pubX].Visibility = VisibilityFollowers
		}, ReportInput{TargetType: "comment", TargetID: comment1, Reason: "spam"}, ErrNotFound},
	}
	for _, c := range cases {
		store := commentStore()
		if c.setup != nil {
			c.setup(store)
		}
		s, _ := newTestService(store)
		if err := s.Report(ctx, userC, c.input); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if len(store.reports) != 0 {
			t.Errorf("%s: no report must be written", c.name)
		}
	}
}

// A malformed targetId is a 404 without reaching the store: the store returns a
// different error on every call, so a call result would be distinguishable from ErrNotFound.
func TestService_ReportMalformedIDSkipsStore(t *testing.T) {
	store := commentStore()
	store.err = errors.New("the store must not be called")
	s, _ := newTestService(store)
	for _, kind := range []string{"publication", "comment"} {
		err := s.Report(context.Background(), userC, ReportInput{TargetType: kind, TargetID: "uuid-degil", Reason: "spam"})
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound (without a store call)", kind, err)
		}
	}
	if len(store.reports) != 0 {
		t.Fatalf("no report must be written: %+v", store.reports)
	}
}

func TestReport_ProfileTarget(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	s := NewService(store, nil, nil, nil)
	ctx := context.Background()
	reporter, target, blocked, suspended := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for i, id := range []string{reporter, target, blocked, suspended} {
		testInsertProfile(t, store, id, fmt.Sprintf("kisi_%d", i))
	}
	if err := store.Block(ctx, blocked, reporter); err != nil { // either direction hides it
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO social.suspensions (user_id) VALUES ($1)`, suspended); err != nil {
		t.Fatal(err)
	}
	report := func(from, to string) error {
		return s.Report(ctx, from, ReportInput{TargetType: "profile", TargetID: to, Reason: "inappropriate"})
	}

	if err := report(reporter, target); err != nil {
		t.Fatalf("visible profile: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM social.reports
		WHERE target_type = 'profile' AND target_id = $1 AND publication_id IS NULL`, target).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows %d, %v; want 1 with NULL publication_id", n, err)
	}
	if err := report(reporter, target); err != nil { // repeat is not an error
		t.Fatal(err)
	}
	if err := report(reporter, blocked); !errors.Is(err, ErrNotFound) {
		t.Fatalf("blocked profile: %v, want ErrNotFound", err)
	}
	if err := report(blocked, reporter); !errors.Is(err, ErrNotFound) {
		t.Fatalf("blocked the other way: %v, want ErrNotFound", err)
	}
	if err := report(reporter, suspended); !errors.Is(err, ErrNotFound) {
		t.Fatalf("suspended profile: %v, want ErrNotFound", err)
	}
	if err := report(reporter, uuid.NewString()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing profile: %v, want ErrNotFound", err)
	}
	if err := report(reporter, reporter); err != nil {
		t.Fatalf("own profile: %v, want accepted", err)
	}
}

func TestReport_SameReporterAfterCloseOpensNewGroup(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	s := NewService(store, nil, nil, nil)
	ctx := context.Background()
	reporter, target := uuid.NewString(), uuid.NewString()
	testInsertProfile(t, store, target, "hedef")
	report := func() {
		t.Helper()
		if err := s.Report(ctx, reporter, ReportInput{TargetType: "profile", TargetID: target, Reason: "spam"}); err != nil {
			t.Fatal(err)
		}
	}
	report()
	if _, err := pool.Exec(ctx, `UPDATE social.reports SET status = 'closed', result = 'dismissed', closed_by = 'a@b.c', closed_at = now()`); err != nil {
		t.Fatal(err)
	}
	report()
	var open, closed int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'open'), count(*) FILTER (WHERE status = 'closed')
		FROM social.reports`).Scan(&open, &closed); err != nil || open != 1 || closed != 1 {
		t.Fatalf("open %d closed %d (%v), want 1 and 1", open, closed, err)
	}
}
