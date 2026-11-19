package social

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestService_SetBlockSelfIsErrSelfBlock(t *testing.T) {
	store := followStore()
	s, _ := newTestService(store)
	ctx := context.Background()
	for _, block := range []bool{true, false} {
		if err := s.SetBlock(ctx, userA, store.profiles[userA].Username, block); !errors.Is(err, ErrSelfBlock) {
			t.Fatalf("block=%v: err = %v", block, err)
		}
	}
	if len(store.blocks) != 0 {
		t.Fatalf("nothing may be blocked: %v", store.blocks)
	}
}

func TestService_SetBlockNotFoundAndForward(t *testing.T) {
	store := followStore()
	s, _ := newTestService(store)
	ctx := context.Background()
	if err := s.SetBlock(ctx, userA, "Bad Name!", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("malformed: %v", err)
	}
	if err := s.SetBlock(ctx, userA, "yok_boyle", true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
	if err := s.SetBlock(ctx, userA, store.profiles[userB].Username, true); err != nil || !store.blocks[[2]string{userA, userB}] {
		t.Fatalf("block: %v %v", err, store.blocks)
	}
	if err := s.SetBlock(ctx, userA, store.profiles[userB].Username, false); err != nil || len(store.blocks) != 0 {
		t.Fatalf("unblock: %v %v", err, store.blocks)
	}
}

func TestService_BlockedPagesAt20(t *testing.T) {
	store := followStore()
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 21; i++ {
		store.blockedList = append(store.blockedList, BlockedProfile{
			ProfileSummary: ProfileSummary{Username: "u"}, BlockedAt: base.Add(-time.Duration(i) * time.Minute), userID: userB,
		})
	}
	s, _ := newTestService(store)
	page, err := s.Blocked(context.Background(), userA, "")
	if err != nil || len(page.Items) != 20 || page.NextCursor == nil {
		t.Fatalf("page = %+v, %v", page, err)
	}
	cur, err := decodeTimeCursor(*page.NextCursor)
	if err != nil || cur.ID != userB || !cur.T.Equal(base.Add(-19*time.Minute)) {
		t.Fatalf("cursor = %+v, %v", cur, err)
	}
	if _, err := s.Blocked(context.Background(), userA, "garbage"); !errors.Is(err, ErrValidation) {
		t.Fatalf("bad cursor: %v", err)
	}
}
