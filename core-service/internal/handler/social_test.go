package handler

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/social"
)

const socialTestUser = "6f1c2a9e-1b2c-4d3e-8f9a-0b1c2d3e4f5a"

// fakeSocialService is a hand-written fake of SocialService. Each field sets
// what the matching method returns; the inputs of the last call are recorded.
type fakeSocialService struct {
	err error

	profile      *social.Profile
	availability *social.UsernameAvailability
	pubResponse  *social.PublicationResponse
	detail       *social.PublicationDetail
	files        *social.PublicationFiles
	page         *social.Page[social.PublicationSummary]
	like         *social.LikeStatus
	follow       *social.FollowStatus
	suggestions  []social.ProfileSummary
	comment      *social.Comment
	commentPage  *social.Page[social.Comment]
	cover        *social.CoverStart
	preview      *social.Preview

	lastUser     string
	lastUsername string
	lastProfile  social.ProfileInput
	lastID       string
	lastRequest  social.PublicationRequest
	lastPatch    social.PublicationPatch
	lastTab      string
	lastKind     string
	lastCursor   string
	lastLimit    int
	lastLike     bool
	lastFollow   bool
	lastComment  social.CommentInput
	lastBlock    bool
	blockedPage  *social.Page[social.BlockedProfile]
	lastReport   social.ReportInput
	status       *social.SocialStatus
	lastTerms    string
}

func (s *fakeSocialService) MyProfile(_ context.Context, userID string) (*social.Profile, error) {
	s.lastUser = userID
	return s.profile, s.err
}

func (s *fakeSocialService) SaveProfile(_ context.Context, userID string, input social.ProfileInput) (*social.Profile, error) {
	s.lastUser, s.lastProfile = userID, input
	return s.profile, s.err
}

func (s *fakeSocialService) CheckUsername(_ context.Context, userID, username string) (*social.UsernameAvailability, error) {
	s.lastUser, s.lastUsername = userID, username
	return s.availability, s.err
}

func (s *fakeSocialService) Profile(_ context.Context, userID, username string) (*social.Profile, error) {
	s.lastUser, s.lastUsername = userID, username
	return s.profile, s.err
}

func (s *fakeSocialService) CreatePublication(_ context.Context, userID string, req social.PublicationRequest) (*social.PublicationResponse, error) {
	s.lastUser, s.lastRequest = userID, req
	return s.pubResponse, s.err
}

func (s *fakeSocialService) Publication(_ context.Context, userID, id string) (*social.PublicationDetail, error) {
	s.lastUser, s.lastID = userID, id
	return s.detail, s.err
}

func (s *fakeSocialService) PublicationBySlug(_ context.Context, userID, slug string) (*social.PublicationDetail, error) {
	s.lastUser, s.lastID = userID, slug
	return s.detail, s.err
}

func (s *fakeSocialService) UpdatePublication(_ context.Context, userID, id string, patch social.PublicationPatch) (*social.PublicationDetail, error) {
	s.lastUser, s.lastID, s.lastPatch = userID, id, patch
	return s.detail, s.err
}

func (s *fakeSocialService) DeletePublication(_ context.Context, userID, id string) error {
	s.lastUser, s.lastID = userID, id
	return s.err
}

func (s *fakeSocialService) Retry(_ context.Context, userID, id string) (*social.PublicationResponse, error) {
	s.lastUser, s.lastID = userID, id
	return s.pubResponse, s.err
}

func (s *fakeSocialService) Files(_ context.Context, userID, id string) (*social.PublicationFiles, error) {
	s.lastUser, s.lastID = userID, id
	return s.files, s.err
}

func (s *fakeSocialService) Feed(_ context.Context, userID, tab, cursor string, limit int) (*social.Page[social.PublicationSummary], error) {
	s.lastUser, s.lastTab, s.lastCursor, s.lastLimit = userID, tab, cursor, limit
	return s.page, s.err
}

func (s *fakeSocialService) ProfilePublications(_ context.Context, userID, username, kind, cursor string, limit int) (*social.Page[social.PublicationSummary], error) {
	s.lastUser, s.lastUsername, s.lastKind, s.lastCursor, s.lastLimit = userID, username, kind, cursor, limit
	return s.page, s.err
}

func (s *fakeSocialService) SetLike(_ context.Context, userID, id string, like bool) (*social.LikeStatus, error) {
	s.lastUser, s.lastID, s.lastLike = userID, id, like
	return s.like, s.err
}

func (s *fakeSocialService) SetFollow(_ context.Context, userID, username string, follow bool) (*social.FollowStatus, error) {
	s.lastUser, s.lastUsername, s.lastFollow = userID, username, follow
	return s.follow, s.err
}

func (s *fakeSocialService) Suggestions(_ context.Context, userID string) ([]social.ProfileSummary, error) {
	s.lastUser = userID
	return s.suggestions, s.err
}

func (s *fakeSocialService) Comments(_ context.Context, userID, id, cursor string, limit int) (*social.Page[social.Comment], error) {
	s.lastUser, s.lastID, s.lastCursor, s.lastLimit = userID, id, cursor, limit
	return s.commentPage, s.err
}

func (s *fakeSocialService) PostComment(_ context.Context, userID, id string, input social.CommentInput) (*social.Comment, error) {
	s.lastUser, s.lastID, s.lastComment = userID, id, input
	return s.comment, s.err
}

func (s *fakeSocialService) DeleteComment(_ context.Context, userID, id string) error {
	s.lastUser, s.lastID = userID, id
	return s.err
}

func (s *fakeSocialService) Report(_ context.Context, userID string, input social.ReportInput) error {
	s.lastUser, s.lastReport = userID, input
	return s.err
}

func (s *fakeSocialService) Covers(_ context.Context, userID, id, cursor string, limit int) (*social.Page[social.PublicationSummary], error) {
	s.lastUser, s.lastID, s.lastCursor, s.lastLimit = userID, id, cursor, limit
	return s.page, s.err
}

func (s *fakeSocialService) StartCover(_ context.Context, userID, id string) (*social.CoverStart, error) {
	s.lastUser, s.lastID = userID, id
	return s.cover, s.err
}

func (s *fakeSocialService) Preview(_ context.Context, slug string) (*social.Preview, error) {
	s.lastID = slug
	return s.preview, s.err
}

func passThrough(c *fiber.Ctx) error { return c.Next() }

// newSocialApp builds the /api/social group with the fake service and
// pass-through limits.
func newSocialApp(s *fakeSocialService, userID string) *fiber.App {
	return newSocialAppWithLimits(s, userID, SocialLimits{Publication: passThrough, Comment: passThrough, Cover: passThrough, Block: passThrough})
}

// newSocialAppWithLimits builds it with the given limits.
func newSocialAppWithLimits(s *fakeSocialService, userID string, l SocialLimits) *fiber.App {
	app := fiber.New()
	group := app.Group("/api/social", asUser(userID))
	NewSocialHandler(s).Routes(group, l)
	return app
}

// doSocialRequest sends the request and returns the status code and the decoded JSON body.
func doSocialRequest(t *testing.T, app *fiber.App, method, path, body string) (int, map[string]any) {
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
	var out map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("body is not JSON (%d): %s", resp.StatusCode, raw)
		}
	}
	return resp.StatusCode, out
}

func errorCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func TestSocialHandler_MyProfileMissing404NoProfile(t *testing.T) {
	s := &fakeSocialService{err: social.ErrNoProfile}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/profile/me", "")
	if status != http.StatusNotFound || errorCode(body) != "no_profile" {
		t.Fatalf("status=%d body=%v", status, body)
	}
	if s.lastUser != socialTestUser {
		t.Fatalf("user was not forwarded: %q", s.lastUser)
	}
}

func TestSocialHandler_MyProfileContractFields(t *testing.T) {
	s := &fakeSocialService{profile: &social.Profile{
		ProfileSummary: social.ProfileSummary{Username: "ali", DisplayName: "Ali", AvatarColor: 3},
		Bio:            "b", IsMe: true,
	}}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/profile/me", "")
	if status != http.StatusOK {
		t.Fatalf("status=%d", status)
	}
	for _, field := range []string{"username", "displayName", "avatarColor", "bio", "stats", "isFollowing", "isMe"} {
		if _, ok := body[field]; !ok {
			t.Errorf("field %s is missing: %v", field, body)
		}
	}
	stats := body["stats"].(map[string]any)
	for _, field := range []string{"songs", "followers", "following", "cover"} {
		if _, ok := stats[field]; !ok {
			t.Errorf("stats.%s is missing", field)
		}
	}
}

func TestSocialHandler_SaveProfileErrorCodes(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{social.ErrUsernameTaken, http.StatusConflict, "username_taken"},
		{social.ErrInvalidUsername, http.StatusUnprocessableEntity, "invalid_username"},
		{wrapValidation("displayName"), http.StatusUnprocessableEntity, "VALIDATION_ERROR"},
		{errors.New("pg is down"), http.StatusInternalServerError, "SERVICE_ERROR"},
	}
	for _, tc := range cases {
		s := &fakeSocialService{err: tc.err}
		status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPut, "/api/social/profile/me",
			`{"username":"ali","displayName":"Ali","bio":""}`)
		if status != tc.status || errorCode(body) != tc.code {
			t.Errorf("%v: status=%d body=%v", tc.err, status, body)
		}
	}
}

func wrapValidation(field string) error { return errors.Join(social.ErrValidation, errors.New(field)) }

func TestSocialHandler_SaveProfileForwardsBody(t *testing.T) {
	s := &fakeSocialService{profile: &social.Profile{}}
	status, _ := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodPut, "/api/social/profile/me",
		`{"username":"ali","displayName":"Ali","bio":"selam"}`)
	if status != http.StatusOK || s.lastProfile != (social.ProfileInput{Username: "ali", DisplayName: "Ali", Bio: "selam"}) {
		t.Fatalf("status=%d input=%+v", status, s.lastProfile)
	}
}

func TestSocialHandler_MalformedBody422(t *testing.T) {
	status, body := doSocialRequest(t, newSocialApp(&fakeSocialService{}, socialTestUser), http.MethodPut, "/api/social/profile/me", `{"username":`)
	if status != http.StatusUnprocessableEntity || errorCode(body) != "VALIDATION_ERROR" {
		t.Fatalf("status=%d body=%v", status, body)
	}
}

func TestSocialHandler_CheckUsernameSuggestionNullOrSet(t *testing.T) {
	s := &fakeSocialService{availability: &social.UsernameAvailability{Available: true}}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/profile/username-availability?username=ali", "")
	if status != http.StatusOK || body["available"] != true || s.lastUsername != "ali" {
		t.Fatalf("status=%d body=%v name=%q", status, body, s.lastUsername)
	}
	if suggestion, present := body["suggestion"]; !present || suggestion != nil {
		t.Fatalf("the oneri field must be present as null: %v", body)
	}
}

func TestSocialHandler_ProfileMissing404NotFound(t *testing.T) {
	s := &fakeSocialService{err: social.ErrNotFound}
	status, body := doSocialRequest(t, newSocialApp(s, socialTestUser), http.MethodGet, "/api/social/profiles/yok", "")
	if status != http.StatusNotFound || errorCode(body) != "NOT_FOUND" || s.lastUsername != "yok" {
		t.Fatalf("status=%d body=%v", status, body)
	}
}

func TestSocialHandler_Unauthenticated401(t *testing.T) {
	status, _ := doSocialRequest(t, newSocialApp(&fakeSocialService{}, ""), http.MethodGet, "/api/social/profile/me", "")
	if status != http.StatusUnauthorized {
		t.Fatalf("status=%d", status)
	}
}

func (s *fakeSocialService) SetBlock(_ context.Context, userID, username string, block bool) error {
	s.lastUser, s.lastUsername, s.lastBlock = userID, username, block
	return s.err
}

func (s *fakeSocialService) Blocked(_ context.Context, userID, cursor string) (*social.Page[social.BlockedProfile], error) {
	s.lastUser, s.lastCursor = userID, cursor
	return s.blockedPage, s.err
}

func (s *fakeSocialService) Status(_ context.Context, userID string) (*social.SocialStatus, error) {
	s.lastUser = userID
	return s.status, s.err
}

func (s *fakeSocialService) AcceptTerms(_ context.Context, userID, version string) error {
	s.lastUser, s.lastTerms = userID, version
	return s.err
}

// legacyNamesFile is the shared list of the removed Turkish names (native 16).
const legacyNamesFile = "../../../../make-singer-doc-16/native/tools/legacy-names.txt"

// TestSocialRoutes_AllEnglish walks every route under /api/social and
// /api/admin and fails when a path segment or parameter name is a removed
// Turkish name. Plain entries match a whole segment, `name*` a prefix and
// `~name` (short, ambiguous tokens) a whole segment as well, the same as the
// route rule of check-legacy-names.mjs. Skipped when the list is absent.
func TestSocialRoutes_AllEnglish(t *testing.T) {
	raw, err := os.ReadFile(legacyNamesFile)
	if err != nil {
		t.Skipf("legacy names list not available: %v", err)
	}
	var exact, prefixes []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "~")
		if strings.HasSuffix(line, "*") {
			prefixes = append(prefixes, strings.TrimSuffix(line, "*"))
		} else {
			exact = append(exact, line)
		}
	}

	app := newSocialApp(&fakeSocialService{}, socialTestUser)
	NewSocialHandler(&fakeSocialService{}).PublicRoutes(app.Group("/api/public"), passThrough)
	NewAdminHandler(&fakeCampaigns{}, &fakeAdmin{}).WithModeration(&fakeModeration{}).Routes(app.Group("/api/admin"))

	checked := 0
	for _, route := range app.GetRoutes() {
		if !strings.HasPrefix(route.Path, "/api/social") && !strings.HasPrefix(route.Path, "/api/admin") && !strings.HasPrefix(route.Path, "/api/public") {
			continue
		}
		checked++
		for _, segment := range strings.Split(route.Path, "/") {
			name := strings.TrimPrefix(segment, ":")
			for _, legacy := range exact {
				if name == legacy {
					t.Errorf("%s %s: segment %q is a legacy name", route.Method, route.Path, segment)
				}
			}
			for _, legacy := range prefixes {
				if strings.HasPrefix(name, legacy) {
					t.Errorf("%s %s: segment %q starts with legacy prefix %q", route.Method, route.Path, segment, legacy)
				}
			}
		}
	}
	if checked < 20 {
		t.Fatalf("only %d routes checked; the walk is broken", checked)
	}
}
