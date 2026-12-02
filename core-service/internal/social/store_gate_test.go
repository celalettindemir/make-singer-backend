package social

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func testExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func testBlock(t *testing.T, pool *pgxpool.Pool, blocker, blocked string) {
	t.Helper()
	testExec(t, pool, `INSERT INTO social.blocks (blocker_id, blocked_id) VALUES ($1, $2)`, blocker, blocked)
}

func testUnblockAll(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	testExec(t, pool, `DELETE FROM social.blocks`)
}

func summaryIDs(items []PublicationSummary) map[string]bool {
	ids := map[string]bool{}
	for _, item := range items {
		ids[item.ID] = true
	}
	return ids
}

func TestCanSee_BlockSuspendRemove(t *testing.T) {
	base := VisibilityInput{OwnerID: "o", ViewerID: "v", Visibility: VisibilityPublic, Status: StatusPublished}
	with := func(f func(*VisibilityInput)) VisibilityInput { in := base; f(&in); return in }
	cases := []struct {
		name   string
		in     VisibilityInput
		detail bool
		want   bool
	}{
		{"removed owner detail", with(func(i *VisibilityInput) { i.ViewerID = "o"; i.Removed = true }), true, false},
		{"removed owner list", with(func(i *VisibilityInput) { i.ViewerID = "o"; i.Removed = true }), false, true},
		{"removed other list", with(func(i *VisibilityInput) { i.Removed = true }), false, false},
		{"removed other detail", with(func(i *VisibilityInput) { i.Removed = true }), true, false},
		{"suspended owner sees own", with(func(i *VisibilityInput) { i.ViewerID = "o"; i.OwnerSuspended = true }), true, true},
		{"suspended other everyone", with(func(i *VisibilityInput) { i.OwnerSuspended = true }), true, false},
		{"suspended other list", with(func(i *VisibilityInput) { i.OwnerSuspended = true }), false, false},
		{"blocked everyone", with(func(i *VisibilityInput) { i.Blocked = true }), true, false},
		{"blocked everyone list", with(func(i *VisibilityInput) { i.Blocked = true }), false, false},
		{"blocked link detail", with(func(i *VisibilityInput) { i.Blocked = true; i.Visibility = VisibilityLink }), true, false},
		{"plain", base, true, true},
	}
	for _, tc := range cases {
		if got := canSee(tc.in, tc.detail); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRelationGate_AllReadPathsBothDirections(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	svc := NewService(store, &fakeQueue{}, signingStorage{}, testR2())
	a, b, c := uuid.NewString(), uuid.NewString(), uuid.NewString()
	testInsertProfile(t, store, a, "alice")
	testInsertProfile(t, store, b, "bob")
	testInsertProfile(t, store, c, "carol")
	pubA := testInsertPublication(t, pool, testPublication{OwnerID: a, Title: "A song"})
	pubC := testInsertPublication(t, pool, testPublication{OwnerID: c, Title: "C song"})
	coverA := testInsertPublication(t, pool, testPublication{OwnerID: a, SourceID: pubC})
	pubB := testInsertPublication(t, pool, testPublication{OwnerID: b, Title: "B song"})
	coverB := testInsertPublication(t, pool, testPublication{OwnerID: b, SourceID: pubC})
	testExec(t, pool, `UPDATE social.publications SET backing_enabled = true WHERE id = ANY($1)`, []string{pubA, pubB})
	testExec(t, pool, `INSERT INTO social.comments (id, publication_id, author_id, text) VALUES (gen_random_uuid(), $1, $2, 'hi')`, pubC, a)
	testInsertFollow(t, pool, b, a)
	testInsertFollow(t, pool, a, b)

	// check asserts that viewer sees none of hidden's content on any read path.
	check := func(t *testing.T, viewer, hidden, hiddenPub, hiddenCover, viewerPub string) {
		t.Helper()
		_ = viewerPub
		news, err := store.FeedNew(ctx, viewer, nil, 50)
		if err != nil {
			t.Fatal(err)
		}
		following, err := store.FeedFollowing(ctx, viewer, nil, 50)
		if err != nil {
			t.Fatal(err)
		}
		forYou, err := store.FeedForYou(ctx, viewer, time.Now().Add(time.Minute), nil, 50)
		if err != nil {
			t.Fatal(err)
		}
		forYouItems := make([]PublicationSummary, 0, len(forYou))
		for _, item := range forYou {
			forYouItems = append(forYouItems, item.PublicationSummary)
		}
		for name, items := range map[string][]PublicationSummary{"FeedNew": news, "FeedFollowing": following, "FeedForYou": forYouItems} {
			ids := summaryIDs(items)
			if ids[hiddenPub] || ids[hiddenCover] {
				t.Errorf("%s leaks the hidden user's publication", name)
			}
		}
		// Suggestions already skips followees, so drop the follows first or
		// this check proves nothing; restore them for the next scenario.
		testExec(t, pool, `DELETE FROM social.follows`)
		suggestions, err := store.Suggestions(ctx, viewer, 10)
		testInsertFollow(t, pool, b, a)
		testInsertFollow(t, pool, a, b)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range suggestions {
			if p.UserID == hidden {
				t.Errorf("Suggestions leaks the hidden user")
			}
		}
		covers, err := store.ListCovers(ctx, pubC, viewer, nil, 50)
		if err != nil {
			t.Fatal(err)
		}
		if summaryIDs(covers)[hiddenCover] {
			t.Errorf("ListCovers leaks the hidden user's cover")
		}
		profile, err := store.ListProfilePublications(ctx, hidden, viewer, false, nil, 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(profile) != 0 {
			t.Errorf("ListProfilePublications leaks %d items", len(profile))
		}
		rec, err := store.GetPublication(ctx, hiddenPub, viewer)
		if err != nil {
			t.Fatal(err)
		}
		if CanSeeDetail(rec.visibilityInput(viewer)) {
			t.Errorf("GetPublication detail is visible")
		}
		// Service level: every call is 404.
		if _, err := svc.SetLike(ctx, viewer, hiddenPub, true); !errors.Is(err, ErrNotFound) {
			t.Errorf("SetLike: %v", err)
		}
		if _, err := svc.PostComment(ctx, viewer, hiddenPub, CommentInput{Text: "hello"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("PostComment: %v", err)
		}
		if _, err := svc.Comments(ctx, viewer, hiddenPub, "", 20); !errors.Is(err, ErrNotFound) {
			t.Errorf("Comments: %v", err)
		}
		if _, err := svc.StartCover(ctx, viewer, hiddenPub); !errors.Is(err, ErrNotFound) {
			t.Errorf("StartCover: %v", err)
		}
		if _, err := svc.Files(ctx, viewer, hiddenPub); !errors.Is(err, ErrNotFound) {
			t.Errorf("Files: %v", err)
		}
		slug := rec.Slug
		if _, err := svc.PublicationBySlug(ctx, viewer, slug); !errors.Is(err, ErrNotFound) {
			t.Errorf("PublicationBySlug: %v", err)
		}
		if _, err := svc.Publication(ctx, viewer, hiddenPub); !errors.Is(err, ErrNotFound) {
			t.Errorf("Publication: %v", err)
		}
	}

	for _, scenario := range []struct{ name, blocker, blocked string }{
		{"A blocks B", a, b}, {"B blocks A", b, a},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			testUnblockAll(t, pool)
			testBlock(t, pool, scenario.blocker, scenario.blocked)
			check(t, b, a, pubA, coverA, pubB)
			check(t, a, b, pubB, coverB, pubA)
		})
	}

	t.Run("control: no block", func(t *testing.T) {
		testUnblockAll(t, pool)
		news, err := store.FeedNew(ctx, b, nil, 50)
		if err != nil || !summaryIDs(news)[pubA] {
			t.Fatalf("without a block B must see A's publication: %v", err)
		}
		testExec(t, pool, `DELETE FROM social.follows`)
		sug, err := store.Suggestions(ctx, b, 10)
		if err != nil {
			t.Fatal(err)
		}
		var suggested bool
		for _, p := range sug {
			suggested = suggested || p.UserID == a
		}
		if !suggested {
			t.Error("without a block or follow B must be suggested A")
		}
	})
}

func TestRelationGate_SuspendedOwnerHiddenFromOthers(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	a, b := uuid.NewString(), uuid.NewString()
	testInsertProfile(t, store, a, "alice")
	testInsertProfile(t, store, b, "bob")
	pubA := testInsertPublication(t, pool, testPublication{OwnerID: a})
	testExec(t, pool, `INSERT INTO social.suspensions (user_id) VALUES ($1)`, a)

	if news, _ := store.FeedNew(ctx, b, nil, 50); summaryIDs(news)[pubA] {
		t.Error("suspended owner's publication in FeedNew for others")
	}
	if news, _ := store.FeedNew(ctx, a, nil, 50); !summaryIDs(news)[pubA] {
		t.Error("the suspended owner still sees their own publication")
	}
	if sug, _ := store.Suggestions(ctx, b, 10); len(sug) != 0 {
		t.Errorf("suspended owner in suggestions: %d", len(sug))
	}
}

func TestSummary_RemovedFlagOnlyInOwnerList(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	a, b := uuid.NewString(), uuid.NewString()
	testInsertProfile(t, store, a, "alice")
	testInsertProfile(t, store, b, "bob")
	pubA := testInsertPublication(t, pool, testPublication{OwnerID: a})
	other := testInsertPublication(t, pool, testPublication{OwnerID: a})
	testExec(t, pool, `UPDATE social.publications SET removed_at = now() WHERE id = $1`, pubA)

	own, err := store.ListProfilePublications(ctx, a, a, false, nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, item := range own {
		if item.ID == pubA {
			found = true
			if !item.Removed {
				t.Error("owner list item must carry Removed=true")
			}
		}
		if item.ID == other && item.Removed {
			t.Error("a normal item must not be flagged")
		}
	}
	if !found {
		t.Fatal("owner must see the removed publication in their list")
	}
	others, err := store.ListProfilePublications(ctx, a, b, false, nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	if summaryIDs(others)[pubA] {
		t.Error("B must not see the removed publication")
	}
	for _, item := range others {
		raw, _ := json.Marshal(item)
		if strings.Contains(string(raw), `"removed"`) {
			t.Errorf("B's JSON has the kaldirildi key: %s", raw)
		}
	}
	feed, err := store.FeedNew(ctx, a, nil, 50)
	if err != nil {
		t.Fatal(err)
	}
	if summaryIDs(feed)[pubA] {
		t.Error("FeedNew must not include the removed publication")
	}
}

func TestPublication_RemovedIs404ForOwner(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	q := &fakeQueue{}
	svc := NewService(store, q, signingStorage{}, testR2())
	a := uuid.NewString()
	testInsertProfile(t, store, a, "alice")
	pubA := testInsertPublication(t, pool, testPublication{OwnerID: a})
	testExec(t, pool, `UPDATE social.publications SET removed_at = now() WHERE id = $1`, pubA)

	if _, err := svc.Publication(ctx, a, pubA); !errors.Is(err, ErrNotFound) {
		t.Errorf("Publication: %v", err)
	}
	if _, err := svc.Files(ctx, a, pubA); !errors.Is(err, ErrNotFound) {
		t.Errorf("Files: %v", err)
	}
	desc := "x"
	if _, err := svc.UpdatePublication(ctx, a, pubA, PublicationPatch{Description: &desc}); !errors.Is(err, ErrNotFound) {
		t.Errorf("UpdatePublication: %v", err)
	}
	if err := svc.DeletePublication(ctx, a, pubA); err != nil {
		t.Errorf("DeletePublication must succeed: %v", err)
	}
}

func TestSummary_BlockedSourceShowsAsDeleted(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	a, b, c := uuid.NewString(), uuid.NewString(), uuid.NewString()
	testInsertProfile(t, store, a, "alice")
	testInsertProfile(t, store, b, "bob")
	testInsertProfile(t, store, c, "carol")
	pubA := testInsertPublication(t, pool, testPublication{OwnerID: a})
	coverC := testInsertPublication(t, pool, testPublication{OwnerID: c, SourceID: pubA})

	list, err := store.ListProfilePublications(ctx, c, b, true, nil, 50)
	if err != nil || len(list) != 1 || list[0].Source == nil || list[0].Source.Deleted || list[0].Source.OwnerUsername != "alice" {
		t.Fatalf("before the block: %+v, %v", list, err)
	}
	testBlock(t, pool, b, a)
	list, err = store.ListProfilePublications(ctx, c, b, true, nil, 50)
	if err != nil || len(list) != 1 || list[0].ID != coverC {
		t.Fatalf("after the block: %+v, %v", list, err)
	}
	if src := list[0].Source; src == nil || !src.Deleted || src.OwnerUsername != "" || src.Title != "" {
		t.Errorf("blocked source must read as deleted with no owner or title: %+v", src)
	}
}

func TestSummary_RemovedOrSuspendedSourceShowsAsDeleted(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	a, b, c := uuid.NewString(), uuid.NewString(), uuid.NewString()
	testInsertProfile(t, store, a, "alice")
	testInsertProfile(t, store, b, "bob")
	testInsertProfile(t, store, c, "carol")
	pubA := testInsertPublication(t, pool, testPublication{OwnerID: a, Title: "Secret title"})
	testInsertPublication(t, pool, testPublication{OwnerID: c, SourceID: pubA})
	source := func() *SourceSummary {
		t.Helper()
		list, err := store.ListProfilePublications(ctx, c, b, true, nil, 50)
		if err != nil || len(list) != 1 || list[0].Source == nil {
			t.Fatalf("list = %+v, %v", list, err)
		}
		return list[0].Source
	}
	if src := source(); src.Deleted || src.Title != "Secret title" || src.OwnerUsername != "alice" {
		t.Fatalf("control: %+v", src)
	}
	testExec(t, pool, `UPDATE social.publications SET removed_at = now() WHERE id = $1`, pubA)
	if src := source(); !src.Deleted || src.Title != "" || src.OwnerUsername != "" {
		t.Errorf("removed source: %+v", src)
	}
	testExec(t, pool, `UPDATE social.publications SET removed_at = NULL WHERE id = $1`, pubA)
	testExec(t, pool, `INSERT INTO social.suspensions (user_id) VALUES ($1)`, a)
	if src := source(); !src.Deleted || src.Title != "" || src.OwnerUsername != "" {
		t.Errorf("suspended owner's source: %+v", src)
	}
	// The suspended owner still sees their own source on others' covers.
	list, err := store.ListProfilePublications(ctx, c, a, true, nil, 50)
	if err != nil || len(list) != 1 || list[0].Source == nil || list[0].Source.Deleted {
		t.Errorf("suspended owner viewing: %+v, %v", list, err)
	}
}

func TestPreview_RemovedOrSuspendedIsNotFound(t *testing.T) {
	pool := testPool(t)
	store := NewPostgresStore(pool)
	ctx := context.Background()
	a := uuid.NewString()
	testInsertProfile(t, store, a, "alice")
	pubA := testInsertPublication(t, pool, testPublication{OwnerID: a, Slug: "PREVIEW1"})
	slug := "PREVIEW1"
	if _, err := store.GetPreview(ctx, slug); err != nil {
		t.Fatalf("control: %v", err)
	}
	testExec(t, pool, `UPDATE social.publications SET removed_at = now() WHERE id = $1`, pubA)
	if _, err := store.GetPreview(ctx, slug); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed: %v", err)
	}
	testExec(t, pool, `UPDATE social.publications SET removed_at = NULL WHERE id = $1`, pubA)
	testExec(t, pool, `INSERT INTO social.suspensions (user_id) VALUES ($1)`, a)
	if _, err := store.GetPreview(ctx, slug); !errors.Is(err, ErrNotFound) {
		t.Errorf("suspended: %v", err)
	}
}
