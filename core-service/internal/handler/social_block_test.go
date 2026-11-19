package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/i18n"
	"github.com/makeasinger/api/internal/social"
	"github.com/makeasinger/api/pkg/response"
)

func TestSocialHandler_BlockRoutes204(t *testing.T) {
	for _, tc := range []struct {
		method string
		block  bool
	}{{http.MethodPut, true}, {http.MethodDelete, false}} {
		s := &fakeSocialService{}
		status, _ := doSocialRawRequest(t, newSocialApp(s, socialTestUser), tc.method, "/api/social/profiller/ayse/engel", "")
		if status != http.StatusNoContent {
			t.Fatalf("%s: status=%d", tc.method, status)
		}
		if s.lastUsername != "ayse" || s.lastBlock != tc.block || s.lastUser != socialTestUser {
			t.Fatalf("%s: forwarded name=%q block=%v user=%q", tc.method, s.lastUsername, s.lastBlock, s.lastUser)
		}
	}
}

func TestSocialHandler_BlockErrorCodes(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{social.ErrSelfBlock, http.StatusUnprocessableEntity, "kendini_engelleme"},
		{social.ErrBlockLimit, http.StatusUnprocessableEntity, "engel_siniri"},
		{social.ErrNotFound, http.StatusNotFound, "bulunamadi"},
	} {
		s := &fakeSocialService{err: tc.err}
		status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPut, "/api/social/profiller/ayse/engel", "")
		if status != tc.status || errorCode(body) != tc.code {
			t.Errorf("%v: status=%d body=%v", tc.err, status, body)
		}
	}
}

func TestSocialHandler_BlockedListShape(t *testing.T) {
	at := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	next := "abc"
	s := &fakeSocialService{blockedPage: &social.Page[social.BlockedProfile]{
		Items:      []social.BlockedProfile{{ProfileSummary: social.ProfileSummary{Username: "ayse", DisplayName: "Ayşe", AvatarColor: 3}, BlockedAt: at}},
		NextCursor: &next,
	}}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/engellenenler?imlec=i1", "")
	if status != http.StatusOK || s.lastCursor != "i1" {
		t.Fatalf("status=%d cursor=%q body=%v", status, s.lastCursor, body)
	}
	items, _ := body["ogeler"].([]any)
	if len(items) != 1 || body["sonrakiImlec"] != "abc" {
		t.Fatalf("body = %v", body)
	}
	item := items[0].(map[string]any)
	if item["kullaniciAdi"] != "ayse" || item["gorunenAd"] != "Ayşe" || item["avatarRengi"] != float64(3) ||
		item["engellemeZamani"] != "2026-11-01T10:00:00Z" || len(item) != 4 {
		t.Fatalf("item = %v", item)
	}
}

// The block limit applies to PUT and DELETE of the block route only.
func TestSocialHandler_BlockLimitOnlyOnBlockRoute(t *testing.T) {
	slowDown := func(c *fiber.Ctx) error {
		return response.Error(c, fiber.StatusTooManyRequests, "yavasla", i18n.KeySlowDown, nil)
	}
	s := &fakeSocialService{blockedPage: &social.Page[social.BlockedProfile]{Items: []social.BlockedProfile{}}}
	app := newSocialAppWithLimits(s, socialTestUser, SocialLimits{Publication: passThrough, Comment: passThrough, Cover: passThrough, Block: slowDown})
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		status, body := doSocialRequest(t, app, method, "/api/social/profiller/ayse/engel", "")
		if status != http.StatusTooManyRequests || errorCode(body) != "yavasla" {
			t.Fatalf("%s: status=%d body=%v", method, status, body)
		}
	}
	if status, _ := doSocialRequest(t, app, http.MethodGet, "/api/social/engellenenler", ""); status != http.StatusOK {
		t.Fatalf("the list must not be rate limited: %d", status)
	}
	if status, _ := doSocialRawRequest(t, app, http.MethodPut, "/api/social/profiller/ayse/takip", ""); status == http.StatusTooManyRequests {
		t.Fatal("follow must not hit the block limit")
	}
}
