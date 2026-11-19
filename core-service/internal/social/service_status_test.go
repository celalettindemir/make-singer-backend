package social

import (
	"context"
	"errors"
	"testing"
	"time"
)

func suspendedStore() *fakeStore {
	store := followStore()
	store.suspended = map[string]bool{userA: true}
	store.publications[pubX] = fakePublication(pubX, userA, "herkes", StatusPublished)
	store.publications[pubY] = fakePublication(pubY, userB, "herkes", StatusPublished)
	return store
}

func TestRequireActive_EveryWriteEndpoint(t *testing.T) {
	s, _ := newTestService(suspendedStore())
	ctx := context.Background()
	calls := map[string]func() error{
		"SaveProfile": func() error {
			_, err := s.SaveProfile(ctx, userA, ProfileInput{Username: "ali", DisplayName: "Ali"})
			return err
		},
		"CreatePublication": func() error {
			_, err := s.CreatePublication(ctx, userA, PublicationRequest{})
			return err
		},
		"UpdatePublication": func() error {
			_, err := s.UpdatePublication(ctx, userA, pubX, PublicationPatch{})
			return err
		},
		"Retry":    func() error { _, err := s.Retry(ctx, userA, pubX); return err },
		"Like":     func() error { _, err := s.SetLike(ctx, userA, pubY, true); return err },
		"Unlike":   func() error { _, err := s.SetLike(ctx, userA, pubY, false); return err },
		"Follow":   func() error { _, err := s.SetFollow(ctx, userA, "berk", true); return err },
		"Unfollow": func() error { _, err := s.SetFollow(ctx, userA, "berk", false); return err },
		"PostComment": func() error {
			_, err := s.PostComment(ctx, userA, pubY, CommentInput{Text: "merhaba"})
			return err
		},
		"StartCover": func() error { _, err := s.StartCover(ctx, userA, pubY); return err },
	}
	for name, call := range calls {
		if err := call(); !errors.Is(err, ErrSuspended) {
			t.Errorf("%s: err = %v, want ErrSuspended", name, err)
		}
	}
}

func TestSuspended_CanDeleteReportBlockAndAccept(t *testing.T) {
	store := suspendedStore()
	store.commentRecords[comment1] = &CommentRecord{ID: comment1, AuthorID: userA, PublicationID: pubY}
	s, _ := newTestService(store)
	ctx := context.Background()
	if err := s.DeletePublication(ctx, userA, pubX); err != nil {
		t.Errorf("DeletePublication: %v", err)
	}
	if err := s.DeleteComment(ctx, userA, comment1); err != nil {
		t.Errorf("DeleteComment: %v", err)
	}
	if err := s.Report(ctx, userA, ReportInput{TargetType: TargetPublication, TargetID: pubY, Reason: "spam"}); errors.Is(err, ErrSuspended) {
		t.Errorf("Report: %v", err)
	}
	if err := s.SetBlock(ctx, userA, "berk", true); err != nil {
		t.Errorf("SetBlock: %v", err)
	}
	if err := s.SetBlock(ctx, userA, "berk", false); err != nil {
		t.Errorf("Unblock: %v", err)
	}
	if err := s.AcceptTerms(ctx, userA, TermsVersion); err != nil {
		t.Errorf("AcceptTerms: %v", err)
	}
}

func TestSaveProfile_SuspendedWithoutProfileIs403(t *testing.T) {
	store := newFakeStore()
	store.suspended = map[string]bool{userA: true}
	s, _ := newTestService(store)
	_, err := s.SaveProfile(context.Background(), userA, ProfileInput{Username: "yeni_ad", DisplayName: "Yeni"})
	if !errors.Is(err, ErrSuspended) {
		t.Fatalf("err = %v, want ErrSuspended", err)
	}
	if len(store.profiles) != 0 {
		t.Fatalf("no profile may be created: %v", store.profiles)
	}
}

func TestStatus_NoProfile(t *testing.T) {
	s, _ := newTestService(newFakeStore())
	st, err := s.Status(context.Background(), userA)
	if err != nil {
		t.Fatal(err)
	}
	if st.Suspended || st.AcceptedTerms != nil || st.CurrentTerms != "2026-11" {
		t.Fatalf("status = %+v", st)
	}
}

func TestStatus_SuspendedAndAccepted(t *testing.T) {
	store := newFakeStore()
	store.suspended = map[string]bool{userA: true}
	store.terms = map[string]string{userA: "2026-11"}
	s, _ := newTestService(store)
	st, err := s.Status(context.Background(), userA)
	if err != nil || !st.Suspended || st.AcceptedTerms == nil || *st.AcceptedTerms != "2026-11" {
		t.Fatalf("status = %+v, %v", st, err)
	}
}

func TestAcceptTerms_WrongVersionIs422(t *testing.T) {
	store := newFakeStore()
	s, _ := newTestService(store)
	for _, v := range []string{"", "2025-01", "2026-12"} {
		if err := s.AcceptTerms(context.Background(), userA, v); !errors.Is(err, ErrValidation) {
			t.Errorf("version %q: err = %v", v, err)
		}
	}
	if len(store.terms) != 0 {
		t.Fatalf("nothing may be stored: %v", store.terms)
	}
}

func TestAcceptTerms_StoresCurrentVersion(t *testing.T) {
	store := newFakeStore()
	s, _ := newTestService(store)
	if err := s.AcceptTerms(context.Background(), userA, TermsVersion); err != nil || store.terms[userA] != TermsVersion {
		t.Fatalf("err=%v terms=%v", err, store.terms)
	}
}

func TestAcceptTerms_UpsertsLatest(t *testing.T) {
	store := NewPostgresStore(testPool(t))
	ctx := context.Background()
	if v, err := store.AcceptedTermsVersion(ctx, userA); err != nil || v != nil {
		t.Fatalf("before: %v %v", v, err)
	}
	if err := store.AcceptTerms(ctx, userA, "2026-05"); err != nil {
		t.Fatal(err)
	}
	if err := store.AcceptTerms(ctx, userA, "2026-11"); err != nil {
		t.Fatal(err)
	}
	v, err := store.AcceptedTermsVersion(ctx, userA)
	if err != nil || v == nil || *v != "2026-11" {
		t.Fatalf("after: %v %v", v, err)
	}
	var n int
	if err := store.pool.QueryRow(ctx, `SELECT count(*) FROM sosyal.kosul_onayi WHERE kullanici_id = $1`, userA).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d, %v", n, err)
	}
}

func TestIsSuspended_Store(t *testing.T) {
	store := NewPostgresStore(testPool(t))
	ctx := context.Background()
	if on, err := store.IsSuspended(ctx, userA); err != nil || on {
		t.Fatalf("before: %v %v", on, err)
	}
	if _, err := store.pool.Exec(ctx,
		`INSERT INTO sosyal.askiya_alma (kullanici_id, baslangic, admin_eposta) VALUES ($1, $2, 'a@b.c')`, userA, time.Now()); err != nil {
		t.Fatal(err)
	}
	if on, err := store.IsSuspended(ctx, userA); err != nil || !on {
		t.Fatalf("after: %v %v", on, err)
	}
}
