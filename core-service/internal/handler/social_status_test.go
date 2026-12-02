package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/makeasinger/api/internal/social"
)

func TestSocialHandler_StatusShape(t *testing.T) {
	terms := "2026-11"
	s := &fakeSocialService{status: &social.SocialStatus{Suspended: true, AcceptedTerms: &terms, CurrentTerms: "2026-11"}}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/status", "")
	if status != http.StatusOK || body["suspended"] != true || body["acceptedTermsVersion"] != "2026-11" || body["currentTermsVersion"] != "2026-11" {
		t.Fatalf("status=%d body=%v", status, body)
	}
	if s.lastUser != socialTestUser {
		t.Fatalf("user = %q", s.lastUser)
	}
}

func TestSocialHandler_StatusNullAcceptedTerms(t *testing.T) {
	s := &fakeSocialService{status: &social.SocialStatus{CurrentTerms: "2026-11"}}
	_, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/status", "")
	v, ok := body["acceptedTermsVersion"]
	if !ok || v != nil || body["suspended"] != false {
		t.Fatalf("body = %v", body)
	}
}

func TestSocialHandler_AcceptTerms(t *testing.T) {
	s := &fakeSocialService{}
	status, _ := doSocialRawRequest(t, newSocialApp(s, socialTestUser), http.MethodPost, "/api/social/terms-acceptance", `{"version":"2026-11"}`)
	if status != http.StatusNoContent || s.lastTerms != "2026-11" {
		t.Fatalf("status=%d terms=%q", status, s.lastTerms)
	}
}

func TestSocialHandler_AcceptTermsBadBodyIs422(t *testing.T) {
	s := &fakeSocialService{}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPost, "/api/social/terms-acceptance", `{bad`)
	if status != http.StatusUnprocessableEntity || errorCode(body) != "VALIDATION_ERROR" {
		t.Fatalf("status=%d body=%v", status, body)
	}
}

func TestSocialHandler_SuspendedIs403InBothLanguages(t *testing.T) {
	for lang, want := range map[string]string{"tr": "Hesabın Keşfet'te askıya alındı.", "en": "Your account is suspended on Discover."} {
		s := &fakeSocialService{err: social.ErrSuspended}
		req := httptest.NewRequest(http.MethodPut, "/api/social/publications/p1/like", strings.NewReader(""))
		req.Header.Set("Accept-Language", lang)
		resp, err := newSocialApp(s, socialTestUser).Test(req)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 512)
		n, _ := resp.Body.Read(buf)
		body := string(buf[:n])
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"discover_suspended"`) || !strings.Contains(body, want) {
			t.Errorf("%s: status=%d body=%s", lang, resp.StatusCode, body)
		}
	}
}

func TestSocialHandler_OffensiveContentIs422WithField(t *testing.T) {
	s := &fakeSocialService{err: &social.ContentError{Field: "text"}}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPut, "/api/social/publications/p1/like", "")
	errBody, _ := body["error"].(map[string]any)
	details, _ := errBody["details"].(map[string]any)
	if status != http.StatusUnprocessableEntity || errBody["code"] != "inappropriate_content" || details["field"] != "text" {
		t.Fatalf("status=%d body=%v", status, body)
	}
	if msg, _ := errBody["message"].(string); msg == "" {
		t.Fatal("message missing")
	}
}
