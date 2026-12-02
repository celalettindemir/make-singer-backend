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

func TestSocialHandler_PostComment201Contract(t *testing.T) {
	s := &fakeSocialService{comment: &social.Comment{
		ID: "y1", Author: social.ProfileSummary{Username: "ali", DisplayName: "Ali", AvatarColor: 1},
		Text: "guzel", CreatedAt: time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC), CanDelete: true,
	}}
	status, raw := doSocialRawRequest(t, newSocialApp(s, socialTestUser), http.MethodPost,
		"/api/social/publications/abc/comments", `{"text":"guzel","timeMs":null}`)
	want := `{"id":"y1","author":{"username":"ali","displayName":"Ali","avatarColor":1},"text":"guzel","timeMs":null,"createdAt":"2026-10-12T09:00:00Z","canDelete":true}`
	if status != http.StatusCreated || raw != want {
		t.Fatalf("status=%d body=%s", status, raw)
	}
	if s.lastID != "abc" || s.lastComment.Text != "guzel" || s.lastComment.TimeMs != nil {
		t.Fatalf("forwarded = %q %+v", s.lastID, s.lastComment)
	}

	doSocialRawRequest(t, newSocialApp(s, socialTestUser), http.MethodPost,
		"/api/social/publications/abc/comments", `{"text":"an","timeMs":1500}`)
	if s.lastComment.TimeMs == nil || *s.lastComment.TimeMs != 1500 {
		t.Fatalf("timeMs was not forwarded: %+v", s.lastComment)
	}
}

func TestSocialHandler_CommentErrorCodes(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{social.ErrCommentsDisabled, http.StatusForbidden, "comments_disabled"},
		{social.ErrNoProfile, http.StatusConflict, "no_profile"},
		{social.ErrNotFound, http.StatusNotFound, "NOT_FOUND"},
		{wrapValidation("text"), http.StatusUnprocessableEntity, "VALIDATION_ERROR"},
	}
	for _, tc := range cases {
		s := &fakeSocialService{err: tc.err}
		status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPost,
			"/api/social/publications/abc/comments", `{"text":"x","timeMs":null}`)
		if status != tc.status || errorCode(body) != tc.code {
			t.Errorf("POST %v: status=%d body=%v", tc.err, status, body)
		}
	}
	s := &fakeSocialService{err: social.ErrCommentsDisabled}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/publications/abc/comments", "")
	if status != http.StatusForbidden || errorCode(body) != "comments_disabled" {
		t.Fatalf("GET: status=%d body=%v", status, body)
	}
	status, body = doSocialRequest(t, newSocialApp(&fakeSocialService{}, socialTestUser), http.MethodPost,
		"/api/social/publications/abc/comments", `{"text":"x","timeMs":1.5}`)
	if status != http.StatusUnprocessableEntity || errorCode(body) != "VALIDATION_ERROR" {
		t.Fatalf("fractional zamanMs: status=%d body=%v", status, body)
	}
}

func TestSocialHandler_CommentsPage(t *testing.T) {
	s := &fakeSocialService{commentPage: &social.Page[social.Comment]{Items: []social.Comment{}}}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet,
		"/api/social/publications/abc/comments?cursor=xyz", "")
	if status != http.StatusOK || s.lastCursor != "xyz" || s.lastLimit != 20 || s.lastID != "abc" {
		t.Fatalf("status=%d cursor=%q limit=%d", status, s.lastCursor, s.lastLimit)
	}
	if v, present := body["nextCursor"]; !present || v != nil {
		t.Fatalf("nextCursor must be null: %v", body)
	}
}

func TestSocialHandler_DeleteComment(t *testing.T) {
	s := &fakeSocialService{}
	status, _ := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodDelete, "/api/social/comments/y9", "")
	if status != http.StatusNoContent || s.lastID != "y9" {
		t.Fatalf("status=%d id=%q", status, s.lastID)
	}
	s.err = social.ErrForbidden
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodDelete, "/api/social/comments/y9", "")
	if status != http.StatusForbidden || errorCode(body) != "FORBIDDEN" {
		t.Fatalf("status=%d body=%v", status, body)
	}
}

// The comment limit applies only to POST on the comments route.
func TestSocialHandler_CommentLimitOnlyOnPost(t *testing.T) {
	slowDown := func(c *fiber.Ctx) error {
		return response.Error(c, fiber.StatusTooManyRequests, "RATE_LIMITED", i18n.KeySlowDown, nil)
	}
	s := &fakeSocialService{
		commentPage: &social.Page[social.Comment]{Items: []social.Comment{}},
		pubResponse: &social.PublicationResponse{},
	}
	app := newSocialAppWithLimits(s, socialTestUser, SocialLimits{Publication: passThrough, Comment: slowDown, Cover: passThrough, Block: passThrough})
	status, body := doSocialRequest(t, app, http.MethodPost, "/api/social/publications/abc/comments", `{"text":"x","timeMs":null}`)
	if status != http.StatusTooManyRequests || errorCode(body) != "RATE_LIMITED" {
		t.Fatalf("POST comment: status=%d body=%v", status, body)
	}
	if status, _ := doSocialRequest(t, app, http.MethodGet, "/api/social/publications/abc/comments", ""); status != http.StatusOK {
		t.Fatalf("GET comments must not be rate limited: %d", status)
	}
	if status, _ := doSocialRequest(t, app, http.MethodDelete, "/api/social/comments/y1", ""); status != http.StatusNoContent {
		t.Fatalf("DELETE comment must not be rate limited: %d", status)
	}
	if status, _ := doSocialRequest(t, app, http.MethodPost, "/api/social/publications", `{}`); status != http.StatusAccepted {
		t.Fatalf("publication must not hit the comment limit: %d", status)
	}
}
