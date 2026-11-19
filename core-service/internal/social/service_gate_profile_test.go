package social

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestProfile_BlockedOrSuspendedIsNotFound(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	svc := NewService(store, &fakeQueue{}, signingStorage{}, testR2())
	a, b := uuid.NewString(), uuid.NewString()
	testInsertProfile(t, store, a, "alice")
	testInsertProfile(t, store, b, "bobby")
	testInsertPublication(t, pool, testPublication{OwnerID: b, Title: "B song"})

	expectHidden := func(label string) {
		t.Helper()
		if _, err := svc.Profile(ctx, a, "bobby"); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: Profile err = %v", label, err)
		}
		if _, err := svc.ProfilePublications(ctx, a, "bobby", "", "", 10); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: ProfilePublications err = %v", label, err)
		}
		if _, err := svc.SetFollow(ctx, a, "bobby", true); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: SetFollow err = %v", label, err)
		}
	}
	if _, err := svc.Profile(ctx, a, "bobby"); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	testBlock(t, pool, a, b)
	expectHidden("viewer blocked owner")
	testUnblockAll(t, pool)
	testBlock(t, pool, b, a)
	expectHidden("owner blocked viewer")
	testUnblockAll(t, pool)
	testExec(t, pool, `INSERT INTO sosyal.askiya_alma (kullanici_id) VALUES ($1)`, b)
	expectHidden("owner suspended")
	// A suspended user can still read their own profile.
	testExec(t, pool, `DELETE FROM sosyal.askiya_alma`)
	testExec(t, pool, `INSERT INTO sosyal.askiya_alma (kullanici_id) VALUES ($1)`, a)
	if _, err := svc.MyProfile(ctx, a); err != nil {
		t.Errorf("MyProfile while suspended: %v", err)
	}
	if _, err := svc.Profile(ctx, a, "alice"); err != nil {
		t.Errorf("own Profile while suspended: %v", err)
	}
	testExec(t, pool, `DELETE FROM sosyal.askiya_alma`)
}

func TestListComments_HidesBlockedSuspendedAndRemoved(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	a, b, c, d := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	testInsertProfile(t, store, a, "alice")
	testInsertProfile(t, store, b, "bobby")
	testInsertProfile(t, store, c, "carol")
	testInsertProfile(t, store, d, "dave1")
	pub := testInsertPublication(t, pool, testPublication{OwnerID: c})
	now := time.Now()
	ca := testInsertComment(t, pool, uuid.NewString(), pub, a, nil, now.Add(-4*time.Second))
	cb := testInsertComment(t, pool, uuid.NewString(), pub, b, nil, now.Add(-3*time.Second))
	cd := testInsertComment(t, pool, uuid.NewString(), pub, d, nil, now.Add(-2*time.Second))
	cc := testInsertComment(t, pool, uuid.NewString(), pub, c, nil, now.Add(-1*time.Second))
	testBlock(t, pool, b, a)
	testExec(t, pool, `INSERT INTO sosyal.askiya_alma (kullanici_id) VALUES ($1)`, d)
	defer testUnblockAll(t, pool)
	defer testExec(t, pool, `DELETE FROM sosyal.askiya_alma`)

	ids := func(viewer string) map[string]Comment {
		t.Helper()
		list, err := store.ListComments(ctx, pub, viewer, nil, 50)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]Comment{}
		for _, cm := range list {
			m[cm.ID] = cm
		}
		return m
	}
	got := ids(b)
	if _, ok := got[ca]; ok {
		t.Error("B sees the comment of A, whom B blocked")
	}
	if _, ok := got[cd]; ok {
		t.Error("B sees the comment of suspended D")
	}
	if _, ok := got[cb]; !ok {
		t.Error("B does not see own comment")
	}
	if _, ok := got[cc]; !ok {
		t.Error("B does not see C's comment")
	}
	// The block holds in the other direction too.
	if _, ok := ids(a)[cb]; ok {
		t.Error("A sees the comment of B, who blocked A")
	}

	testUnblockAll(t, pool)
	testExec(t, pool, `UPDATE sosyal.yorum SET kaldirilma = now() WHERE id = $1`, ca)
	own := ids(a)[ca]
	if !own.Removed || own.Text != "" {
		t.Errorf("author view of a removed comment = %+v", own)
	}
	if _, ok := ids(c)[ca]; ok {
		t.Error("C sees a removed comment")
	}
	if _, ok := ids(b)[ca]; ok {
		t.Error("B sees a removed comment")
	}
}

func TestReport_CommentTargetHiddenIsNotFound(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	svc := NewService(store, &fakeQueue{}, signingStorage{}, testR2())
	a, b, c := uuid.NewString(), uuid.NewString(), uuid.NewString()
	testInsertProfile(t, store, a, "alice")
	testInsertProfile(t, store, b, "bobby")
	testInsertProfile(t, store, c, "carol")
	pub := testInsertPublication(t, pool, testPublication{OwnerID: c})
	comment := testInsertComment(t, pool, uuid.NewString(), pub, b, nil, time.Now())
	report := func() error {
		return svc.Report(ctx, a, ReportInput{TargetType: TargetComment, TargetID: comment, Reason: "spam"})
	}
	if err := report(); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	testBlock(t, pool, a, b)
	if err := report(); !errors.Is(err, ErrNotFound) {
		t.Errorf("blocked author: %v", err)
	}
	testUnblockAll(t, pool)
	testExec(t, pool, `INSERT INTO sosyal.askiya_alma (kullanici_id) VALUES ($1)`, b)
	if err := report(); !errors.Is(err, ErrNotFound) {
		t.Errorf("suspended author: %v", err)
	}
	testExec(t, pool, `DELETE FROM sosyal.askiya_alma`)
	testExec(t, pool, `UPDATE sosyal.yorum SET kaldirilma = now() WHERE id = $1`, comment)
	if err := report(); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed comment: %v", err)
	}
}
