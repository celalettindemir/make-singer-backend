package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/social"
)

func TestSocialHandler_FollowResponse(t *testing.T) {
	for _, tc := range []struct {
		method string
		follow bool
	}{{http.MethodPut, true}, {http.MethodDelete, false}} {
		s := &fakeSocialService{follow: &social.FollowStatus{Followers: 4, FollowedByMe: tc.follow}}
		status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), tc.method, "/api/social/profiles/ayse/follow", "")
		if status != http.StatusOK || body["followers"] != float64(4) || body["isFollowing"] != tc.follow {
			t.Fatalf("%s: status=%d body=%v", tc.method, status, body)
		}
		if s.lastUsername != "ayse" || s.lastFollow != tc.follow || s.lastUser != socialTestUser {
			t.Fatalf("%s: forwarded name=%q follow=%v", tc.method, s.lastUsername, s.lastFollow)
		}
	}
}

func TestSocialHandler_SelfFollow422(t *testing.T) {
	s := &fakeSocialService{err: social.ErrSelfFollow}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPut, "/api/social/profiles/ben/follow", "")
	if status != http.StatusUnprocessableEntity || errorCode(body) != "self_follow" {
		t.Fatalf("status=%d body=%v", status, body)
	}
}

func TestSocialHandler_FollowMissingProfile404(t *testing.T) {
	s := &fakeSocialService{err: social.ErrNotFound}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodDelete, "/api/social/profiles/yok/follow", "")
	if status != http.StatusNotFound || errorCode(body) != "NOT_FOUND" {
		t.Fatalf("status=%d body=%v", status, body)
	}
}

func TestSocialHandler_SuggestionsArray(t *testing.T) {
	s := &fakeSocialService{suggestions: []social.ProfileSummary{{Username: "ayse", DisplayName: "Ayse", AvatarColor: 2}}}
	app := newSocialApp(s, socialTestUser)
	status, raw := doSocialRawRequest(t, app, http.MethodGet, "/api/social/suggestions", "")
	if status != http.StatusOK || raw != `[{"username":"ayse","displayName":"Ayse","avatarColor":2}]` {
		t.Fatalf("status=%d body=%s", status, raw)
	}
	s.suggestions = []social.ProfileSummary{}
	if _, raw := doSocialRawRequest(t, app, http.MethodGet, "/api/social/suggestions", ""); raw != `[]` {
		t.Fatalf("empty suggestions must be []: %s", raw)
	}
}

// doSocialRawRequest sends the request and returns the status code and the
// raw body (for endpoints that return arrays).
func doSocialRawRequest(t *testing.T, app *fiber.App, method, path, body string) (int, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}
