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
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/durum", "")
	if status != http.StatusOK || body["askida"] != true || body["onaylananKosulSurumu"] != "2026-11" || body["gecerliKosulSurumu"] != "2026-11" {
		t.Fatalf("status=%d body=%v", status, body)
	}
	if s.lastUser != socialTestUser {
		t.Fatalf("user = %q", s.lastUser)
	}
}

func TestSocialHandler_StatusNullAcceptedTerms(t *testing.T) {
	s := &fakeSocialService{status: &social.SocialStatus{CurrentTerms: "2026-11"}}
	_, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/durum", "")
	v, ok := body["onaylananKosulSurumu"]
	if !ok || v != nil || body["askida"] != false {
		t.Fatalf("body = %v", body)
	}
}

func TestSocialHandler_AcceptTerms(t *testing.T) {
	s := &fakeSocialService{}
	status, _ := doSocialRawRequest(t, newSocialApp(s, socialTestUser), http.MethodPost, "/api/social/kosul-onayi", `{"surum":"2026-11"}`)
	if status != http.StatusNoContent || s.lastTerms != "2026-11" {
		t.Fatalf("status=%d terms=%q", status, s.lastTerms)
	}
}

func TestSocialHandler_AcceptTermsBadBodyIs422(t *testing.T) {
	s := &fakeSocialService{}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPost, "/api/social/kosul-onayi", `{bad`)
	if status != http.StatusUnprocessableEntity || errorCode(body) != "dogrulama" {
		t.Fatalf("status=%d body=%v", status, body)
	}
}

func TestSocialHandler_SuspendedIs403InBothLanguages(t *testing.T) {
	for lang, want := range map[string]string{"tr": "Hesabın Keşfet'te askıya alındı.", "en": "Your account is suspended on Discover."} {
		s := &fakeSocialService{err: social.ErrSuspended}
		req := httptest.NewRequest(http.MethodPut, "/api/social/yayinlar/p1/begeni", strings.NewReader(""))
		req.Header.Set("Accept-Language", lang)
		resp, err := newSocialApp(s, socialTestUser).Test(req)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 512)
		n, _ := resp.Body.Read(buf)
		body := string(buf[:n])
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"kesfet_askida"`) || !strings.Contains(body, want) {
			t.Errorf("%s: status=%d body=%s", lang, resp.StatusCode, body)
		}
	}
}

func TestSocialHandler_OffensiveContentIs422WithField(t *testing.T) {
	s := &fakeSocialService{err: &social.ContentError{Field: "metin"}}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPut, "/api/social/yayinlar/p1/begeni", "")
	errBody, _ := body["error"].(map[string]any)
	details, _ := errBody["details"].(map[string]any)
	if status != http.StatusUnprocessableEntity || errBody["code"] != "uygunsuz_icerik" || details["alan"] != "metin" {
		t.Fatalf("status=%d body=%v", status, body)
	}
	if msg, _ := errBody["message"].(string); msg == "" {
		t.Fatal("message missing")
	}
}
