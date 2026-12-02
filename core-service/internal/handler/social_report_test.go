package handler

import (
	"net/http"
	"testing"

	"github.com/makeasinger/api/internal/social"
)

func TestSocialHandler_Report201NoBody(t *testing.T) {
	s := &fakeSocialService{}
	status, raw := doSocialRawRequest(t, newSocialApp(s, socialTestUser), http.MethodPost, "/api/social/reports",
		`{"targetType":"comment","targetId":"c1","reason":"spam","description":"x"}`)
	if status != http.StatusCreated || raw != "" {
		t.Fatalf("status=%d body=%q", status, raw)
	}
	if s.lastReport != (social.ReportInput{TargetType: "comment", TargetID: "c1", Reason: "spam", Description: "x"}) {
		t.Fatalf("forwarded = %+v", s.lastReport)
	}
	// description is optional.
	if status, _ := doSocialRawRequest(t, newSocialApp(s, socialTestUser), http.MethodPost, "/api/social/reports",
		`{"targetType":"publication","targetId":"y1","reason":"other"}`); status != http.StatusCreated || s.lastReport.Description != "" {
		t.Fatalf("without a description: status=%d %+v", status, s.lastReport)
	}
}

func TestSocialHandler_ReportErrors(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{social.ErrNotFound, http.StatusNotFound, "NOT_FOUND"},
		{wrapValidation("reason"), http.StatusUnprocessableEntity, "VALIDATION_ERROR"},
	} {
		status, body := doSocialRequest(t, newSocialApp(&fakeSocialService{err: tc.err}, socialTestUser), http.MethodPost,
			"/api/social/reports", `{"targetType":"publication","targetId":"y1","reason":"spam"}`)
		if status != tc.status || errorCode(body) != tc.code {
			t.Errorf("%v: status=%d body=%v", tc.err, status, body)
		}
	}
}
