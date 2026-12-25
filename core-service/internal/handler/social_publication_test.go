package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/social"
)

func sampleDetail() *social.PublicationDetail {
	detail := &social.PublicationDetail{Status: social.StatusPublished, Visibility: social.VisibilityPublic}
	detail.ID, detail.Slug, detail.Title = "y1", "Ab3dEf9h", "Gece"
	detail.Waveform = []float64{}
	detail.Structure = []social.StructureItem{}
	detail.Lyrics = social.Lyrics{Sections: []social.LyricsSection{}}
	detail.CreatedAt = time.Date(2026, 10, 12, 10, 0, 0, 0, time.UTC)
	return detail
}

func TestSocialHandler_CreatePublication202(t *testing.T) {
	s := &fakeSocialService{pubResponse: &social.PublicationResponse{ID: "y1", Slug: "Ab3dEf9h", Status: social.StatusPreparing}}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPost, "/api/social/publications",
		`{"title":"Gece","visibility":"public","backingEnabled":true,"masterUrl":"masters/u/p/m.wav","stems":[{"id":"d","instrument":"drums","url":"stems/u/p/d.mp3","duration":12.5}],"bpm":120,"durationSec":184,"key":{"tonic":"A","mode":"minor"},"sourcePublicationId":null}`)
	if status != http.StatusAccepted || body["status"] != "preparing" || body["id"] != "y1" || body["slug"] != "Ab3dEf9h" {
		t.Fatalf("status=%d body=%v", status, body)
	}
	if s.lastRequest.Title != "Gece" || len(s.lastRequest.Stems) != 1 || s.lastRequest.Stems[0].Duration != 12.5 || s.lastRequest.SourcePublicationID != nil {
		t.Fatalf("request = %+v", s.lastRequest)
	}
}

func TestSocialHandler_CreatePublicationErrorCodes(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{social.ErrNoProfile, http.StatusConflict, "no_profile"},
		{social.ErrOwnership, http.StatusForbidden, "not_owner"},
		{social.ErrSourceNotFound, http.StatusNotFound, "source_not_found"},
		{social.ErrBackingDisabled, http.StatusForbidden, "backing_disabled"},
		{social.ErrValidation, http.StatusUnprocessableEntity, "VALIDATION_ERROR"},
	}
	for _, tc := range cases {
		status, body := doSocialRequest(t, newSocialApp(&fakeSocialService{err: tc.err}, socialTestUser), http.MethodPost, "/api/social/publications", `{}`)
		if status != tc.status || errorCode(body) != tc.code {
			t.Errorf("%v: status=%d body=%v", tc.err, status, body)
		}
	}
}

func TestSocialHandler_CreatePublicationRateLimit(t *testing.T) {
	app := fiber.New()
	group := app.Group("/api/social", asUser(socialTestUser))
	NewSocialHandler(&fakeSocialService{}).Routes(group, SocialLimits{Publication: func(c *fiber.Ctx) error {
		return c.Status(http.StatusTooManyRequests).JSON(fiber.Map{"error": fiber.Map{"code": "RATE_LIMITED", "message": "x"}})
	}, Comment: passThrough, Cover: passThrough, Block: passThrough})
	if status, _ := doSocialRequest(t, app, http.MethodPost, "/api/social/publications", `{}`); status != http.StatusTooManyRequests {
		t.Fatalf("the publication limit must apply to POST /publications: %d", status)
	}
	if status, _ := doSocialRequest(t, app, http.MethodGet, "/api/social/publications/y1", ""); status == http.StatusTooManyRequests {
		t.Fatal("the publication limit must not apply to read endpoints")
	}
}

// PublicationDetail contract: visibility is always present, kaynak as null,
// and waveform as an array.
func TestSocialHandler_PublicationDetailContractFields(t *testing.T) {
	s := &fakeSocialService{detail: sampleDetail()}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/publications/y1", "")
	if status != http.StatusOK || s.lastID != "y1" {
		t.Fatalf("status=%d", status)
	}
	for _, field := range []string{"id", "slug", "title", "owner", "genre", "bpm", "key", "durationSec", "waveform",
		"likeCount", "commentCount", "coverCount", "likedByMe", "backingEnabled", "source", "createdAt",
		"description", "commentsEnabled", "lyrics", "structure", "status", "isMine", "visibility"} {
		if _, ok := body[field]; !ok {
			t.Errorf("field %s is missing", field)
		}
	}
	if body["source"] != nil {
		t.Errorf("kaynak must be null: %v", body["source"])
	}
	if _, isArray := body["waveform"].([]any); !isArray {
		t.Errorf("waveform must be an array: %v", body["waveform"])
	}
	if body["createdAt"] != "2026-10-12T10:00:00Z" {
		t.Errorf("createdAt must be RFC3339: %v", body["createdAt"])
	}
	tone := body["key"].(map[string]any)
	if _, ok := tone["tonic"]; !ok {
		t.Errorf("key.tonic is missing: %v", tone)
	}
}

func TestSocialHandler_SlugAndMissing404(t *testing.T) {
	s := &fakeSocialService{detail: sampleDetail()}
	if status, _ := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/s/Ab3dEf9h", ""); status != http.StatusOK || s.lastID != "Ab3dEf9h" {
		t.Fatalf("slug status=%d last=%q", status, s.lastID)
	}
	status, body := doSocialRequest(t, newSocialApp(&fakeSocialService{err: social.ErrNotFound}, socialTestUser), http.MethodGet, "/api/social/s/Ab3dEf9h", "")
	if status != http.StatusNotFound || errorCode(body) != "NOT_FOUND" {
		t.Fatalf("status=%d body=%v", status, body)
	}
}

func TestSocialHandler_UpdatePublicationOnlySentFields(t *testing.T) {
	s := &fakeSocialService{detail: sampleDetail()}
	status, _ := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPatch, "/api/social/publications/y1", `{"visibility":"link"}`)
	if status != http.StatusOK {
		t.Fatalf("status=%d", status)
	}
	if s.lastPatch.Visibility == nil || *s.lastPatch.Visibility != "link" || s.lastPatch.Description != nil || s.lastPatch.BackingEnabled != nil || s.lastPatch.CommentsEnabled != nil {
		t.Fatalf("patch = %+v", s.lastPatch)
	}
	status, body := doSocialRequest(t, newSocialApp(&fakeSocialService{err: social.ErrNoStems}, socialTestUser), http.MethodPatch, "/api/social/publications/y1", `{"backingEnabled":true}`)
	if status != http.StatusUnprocessableEntity || errorCode(body) != "no_stems" {
		t.Fatalf("no_stems: status=%d body=%v", status, body)
	}
}

func TestSocialHandler_DeletePublication204And404(t *testing.T) {
	s := &fakeSocialService{}
	if status, _ := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodDelete, "/api/social/publications/y1", ""); status != http.StatusNoContent || s.lastID != "y1" {
		t.Fatalf("status=%d", status)
	}
	if status, _ := doSocialRequest(t, newSocialApp(&fakeSocialService{err: social.ErrNotFound}, socialTestUser), http.MethodDelete, "/api/social/publications/y1", ""); status != http.StatusNotFound {
		t.Fatalf("status=%d", status)
	}
}

func TestSocialHandler_Retry202And409(t *testing.T) {
	s := &fakeSocialService{pubResponse: &social.PublicationResponse{ID: "y1", Slug: "Ab3dEf9h", Status: social.StatusPreparing}}
	if status, _ := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPost, "/api/social/publications/y1/retry", ""); status != http.StatusAccepted {
		t.Fatalf("status=%d", status)
	}
	status, body := doSocialRequest(t, newSocialApp(&fakeSocialService{err: social.ErrInvalidStatus}, socialTestUser), http.MethodPost, "/api/social/publications/y1/retry", "")
	if status != http.StatusConflict || errorCode(body) != "invalid_state" {
		t.Fatalf("status=%d body=%v", status, body)
	}
}

func TestSocialHandler_FilesMasterURL(t *testing.T) {
	expiresAt := time.Date(2026, 10, 12, 11, 0, 0, 0, time.UTC)
	s := &fakeSocialService{files: &social.PublicationFiles{Master: social.FileLink{URL: "https://imzali/x", ExpiresAt: &expiresAt}}}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPost, "/api/social/publications/y1/files", "")
	master, _ := body["master"].(map[string]any)
	if status != http.StatusOK || master["url"] != "https://imzali/x" || master["expiresAt"] != "2026-10-12T11:00:00Z" {
		t.Fatalf("status=%d body=%v", status, body)
	}
}

// The world the app chose reaches the service as it is.
func TestSocialHandler_CreatePublicationWorld(t *testing.T) {
	s := &fakeSocialService{pubResponse: &social.PublicationResponse{ID: "p1", Slug: "Ab3dEf9h", Status: social.StatusPreparing}}
	status, _ := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPost, "/api/social/publications", `{"title":"Gece","worldId":"folk-sad-1"}`)
	if status != 202 || s.lastRequest.WorldID == nil || *s.lastRequest.WorldID != "folk-sad-1" {
		t.Fatalf("status %d, request = %+v", status, s.lastRequest)
	}
}
