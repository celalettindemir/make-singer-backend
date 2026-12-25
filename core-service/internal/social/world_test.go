package social

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestNormalizePublicationRequest_World(t *testing.T) {
	for _, id := range []string{"folk-sad-1", "a", strings.Repeat("a", 40)} {
		req := validRequest()
		req.WorldID = &id
		if err := normalizePublicationRequest(&req); err != nil || req.WorldID == nil || *req.WorldID != id {
			t.Errorf("%q must be accepted: %v", id, err)
		}
	}
	for _, id := range []string{strings.Repeat("a", 41), "Folk-sad-1", "folk_sad", "folk sad", "folk\x00", "folk-sad-1\n", "ş"} {
		req := validRequest()
		req.WorldID = &id
		if err := normalizePublicationRequest(&req); !errors.Is(err, ErrValidation) {
			t.Errorf("%q must be refused: %v", id, err)
		}
	}
	empty := ""
	req := validRequest()
	req.WorldID = &empty
	if err := normalizePublicationRequest(&req); err != nil || req.WorldID != nil {
		t.Errorf("an empty world counts as absent: %v %v", req.WorldID, err)
	}
}

func TestService_CreatePublication_World(t *testing.T) {
	world := "folk-sad-1"
	store := storeWithProfile()
	s, _ := newTestService(store)
	req := publicationRequestA()
	req.WorldID = &world
	if _, err := s.CreatePublication(context.Background(), userA, req); err != nil {
		t.Fatal(err)
	}
	if store.inserted[0].WorldID != world {
		t.Fatalf("world = %q", store.inserted[0].WorldID)
	}
	bad := "Folk"
	req = publicationRequestA()
	req.WorldID = &bad
	if _, err := s.CreatePublication(context.Background(), userA, req); !errors.Is(err, ErrValidation) || len(store.inserted) != 1 {
		t.Fatalf("a bad world must not be saved: %v, %d rows", err, len(store.inserted))
	}
}

func TestService_StartCover_CarriesSourceWorld(t *testing.T) {
	store := coverStore()
	store.publications[pubX].Genre, store.publications[pubX].WorldID = "jazz", "jazz-romantic-1"
	s, _ := newTestService(store)
	start, err := s.StartCover(context.Background(), userA, pubX)
	if err != nil {
		t.Fatal(err)
	}
	if start.Source.Genre != "jazz" || start.Source.WorldID != "jazz-romantic-1" {
		t.Fatalf("source = %+v", start.Source)
	}
}

// Without a world the keys are absent, so older apps and old rows look as before.
func TestPublication_WorldJSON(t *testing.T) {
	plain, _ := json.Marshal(PublicationSummary{Source: &SourceSummary{}})
	if strings.Contains(string(plain), "worldId") || strings.Count(string(plain), `"genre"`) != 1 {
		t.Fatalf("absent world must leave no key: %s", plain)
	}
	full, _ := json.Marshal(PublicationSummary{WorldID: "a-1", Source: &SourceSummary{Genre: "pop", WorldID: "b-1"}})
	if !strings.Contains(string(full), `"worldId":"a-1"`) || !strings.Contains(string(full), `"worldId":"b-1"`) {
		t.Fatalf("world missing: %s", full)
	}
}

func TestPostgresStore_World(t *testing.T) {
	pool, store, me, _, stranger := setupFeed(t)
	ctx := context.Background()

	original := samplePublicationInsert(stranger)
	original.WorldID = "folk-sad-1"
	original.Genre = "folk"
	if err := store.InsertPublication(ctx, original); err != nil {
		t.Fatal(err)
	}
	testExec(t, pool, `UPDATE social.publications SET status = 'published' WHERE id = $1`, original.ID)
	old := testInsertPublication(t, pool, testPublication{OwnerID: stranger})
	cover := testInsertPublication(t, pool, testPublication{OwnerID: me, SourceID: original.ID})

	worldOf := func(items []PublicationSummary, err error, id string) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.ID == id {
				return item.WorldID
			}
		}
		t.Fatalf("%s is not listed", id)
		return ""
	}
	detail, err := store.GetPublication(ctx, original.ID, me)
	if err != nil || detail.WorldID != "folk-sad-1" {
		t.Fatalf("detail = %+v, %v", detail, err)
	}
	if bySlug, err := store.GetPublicationBySlug(ctx, original.Slug, me); err != nil || bySlug.WorldID != "folk-sad-1" {
		t.Fatalf("slug = %+v, %v", bySlug, err)
	}
	feed, err := store.FeedNew(ctx, me, nil, 10)
	if got := worldOf(feed, err, original.ID); got != "folk-sad-1" {
		t.Errorf("feed world = %q", got)
	}
	if got := worldOf(feed, err, old); got != "" {
		t.Errorf("a row from before has no world: %q", got)
	}
	list, err := store.ListProfilePublications(ctx, stranger, me, false, nil, 10)
	if got := worldOf(list, err, original.ID); got != "folk-sad-1" {
		t.Errorf("profile world = %q", got)
	}

	source := func() *SourceSummary {
		t.Helper()
		items, err := store.ListCovers(ctx, original.ID, me, nil, 10)
		if err != nil || len(items) != 1 || items[0].ID != cover || items[0].Source == nil {
			t.Fatalf("covers = %+v, %v", items, err)
		}
		return items[0].Source
	}
	if s := source(); s.Genre != "folk" || s.WorldID != "folk-sad-1" {
		t.Errorf("source = %+v", s)
	}
	// Moderation hides everything about the original, its picture included.
	testExec(t, pool, `UPDATE social.publications SET removed_at = now() WHERE id = $1`, original.ID)
	if s := source(); !s.Deleted || s.Genre != "" || s.WorldID != "" {
		t.Errorf("masked source leaks: %+v", s)
	}
	testExec(t, pool, `UPDATE social.publications SET removed_at = NULL WHERE id = $1`, original.ID)
	testBlock(t, pool, stranger, me)
	if s := source(); s.Genre != "" || s.WorldID != "" {
		t.Errorf("blocked source leaks: %+v", s)
	}
	testUnblockAll(t, pool)

	// An edit leaves the world alone; the column takes no malformed value past the rules.
	description := "yeni"
	if err := store.UpdatePublication(ctx, original.ID, stranger, PublicationPatch{Description: &description}); err != nil {
		t.Fatal(err)
	}
	if rec, _ := store.GetPublication(ctx, original.ID, uuid.NewString()); rec.WorldID != "folk-sad-1" {
		t.Errorf("edited world = %q", rec.WorldID)
	}
}

// The whole way over the real database: a song is published, another user opens it, sings over it and publishes the cover.
func TestPublicationWorld_FromSongToCover(t *testing.T) {
	_, store, singer, _, owner := setupFeed(t)
	ctx := context.Background()
	s := NewService(store, &fakeQueue{}, nil, testR2())
	request := func(user, genre, world string) PublicationRequest {
		req := validRequest()
		req.MasterURL = "masters/" + user + "/p1/m1.wav"
		req.Stems[0].URL = "stems/" + user + "/p1/drums.mp3"
		req.Genre, req.WorldID = genre, &world
		return req
	}
	publish := func(user string, req PublicationRequest) PublicationSummary {
		t.Helper()
		created, err := s.CreatePublication(ctx, user, req)
		if err != nil {
			t.Fatal(err)
		}
		stems := []StemRecord{{ID: "drums", Instrument: "drums", Duration: 184, Key: "publications/" + created.ID + "/drums.mp3"}}
		if err := store.Publish(ctx, created.ID, PreparationResult{MasterKey: "publications/" + created.ID + "/m.mp3", Stems: stems}); err != nil {
			t.Fatal(err)
		}
		got, err := s.Publication(ctx, singer, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		theirs, err := s.Publication(ctx, owner, created.ID)
		if err != nil || theirs.WorldID != got.WorldID {
			t.Fatalf("both users must see one picture: %q, %+v, %v", got.WorldID, theirs, err)
		}
		return got.PublicationSummary
	}

	original := publish(owner, request(owner, "folk", "folk-sad-1"))
	if original.WorldID != "folk-sad-1" {
		t.Fatalf("original = %+v", original)
	}
	start, err := s.StartCover(ctx, singer, original.ID)
	if err != nil || start.Source.WorldID != "folk-sad-1" || start.Source.Genre != "folk" {
		t.Fatalf("start = %+v, %v", start, err)
	}
	req := request(singer, "folk", "folk-sad-2")
	req.Stems = nil
	req.BackingEnabled = false
	req.SourcePublicationID = &original.ID
	cover := publish(singer, req)
	if cover.WorldID != "folk-sad-2" || cover.Source == nil || cover.Source.WorldID != "folk-sad-1" || cover.Source.Genre != "folk" {
		t.Fatalf("cover = %+v, source = %+v", cover, cover.Source)
	}
}
