package handler

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/makeasinger/api/internal/middleware"
	"github.com/makeasinger/api/internal/social"
)

type fakeModeration struct {
	calls []string
	err   error
	page  *social.ReportGroupPage
}

func (f *fakeModeration) rec(format string, a ...any) error {
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
	return f.err
}

func (f *fakeModeration) Groups(_ context.Context, status, cursor string) (*social.ReportGroupPage, error) {
	if err := f.rec("groups %s %s", status, cursor); err != nil {
		return nil, err
	}
	return f.page, nil
}
func (f *fakeModeration) ReportDetail(_ context.Context, tt, id string) (*social.ReportDetail, error) {
	if err := f.rec("detail %s %s", tt, id); err != nil {
		return nil, err
	}
	return &social.ReportDetail{Reports: []social.ReportEntry{}}, nil
}
func (f *fakeModeration) RemoveTarget(_ context.Context, a, tt, id, n string) error {
	return f.rec("remove %s %s %s %q", a, tt, id, n)
}
func (f *fakeModeration) Dismiss(_ context.Context, a, tt, id, n string) error {
	return f.rec("dismiss %s %s %s %q", a, tt, id, n)
}
func (f *fakeModeration) CloseDeletedTarget(_ context.Context, a, tt, id, n string) error {
	return f.rec("close %s %s %s %q", a, tt, id, n)
}
func (f *fakeModeration) CleanProfile(_ context.Context, a, id string, reset bool, n string) error {
	return f.rec("clean %s %s %v %q", a, id, reset, n)
}
func (f *fakeModeration) Suspend(_ context.Context, a, id, n string) error {
	return f.rec("suspend %s %s %q", a, id, n)
}
func (f *fakeModeration) Unsuspend(_ context.Context, a, id, n string) error {
	return f.rec("unsuspend %s %s %q", a, id, n)
}
func (f *fakeModeration) UserModeration(_ context.Context, id string) (*social.UserModeration, error) {
	if err := f.rec("user %s", id); err != nil {
		return nil, err
	}
	return &social.UserModeration{Log: []social.ModerationLogEntry{}}, nil
}

func newModerationApp(m AdminModeration) *fiber.App {
	app := fiber.New()
	g := app.Group("/api/admin", func(c *fiber.Ctx) error {
		c.Locals(middleware.LocalAdminEmail, "celal258@gmail.com")
		return c.Next()
	})
	NewAdminHandler(&fakeCampaigns{}, &fakeAdmin{}).WithModeration(m).Routes(g)
	return app
}

const tid = "3f2c8a10-5b7e-4c1d-9a2f-6e8b0c4d2a71"

func TestAdminModeration_ActionsHappyPath(t *testing.T) {
	cases := []struct{ path, body, want string }{
		{"/reports/publication/" + tid + "/remove", `{"note":"n"}`, `remove celal258@gmail.com publication ` + tid + ` "n"`},
		{"/reports/comment/" + tid + "/dismiss", `{}`, `dismiss celal258@gmail.com comment ` + tid + ` ""`},
		{"/reports/publication/" + tid + "/close", ``, `close celal258@gmail.com publication ` + tid + ` ""`},
		{"/reports/profile/" + tid + "/profile-clean", `{"resetUsername":true,"note":"x"}`, `clean celal258@gmail.com ` + tid + ` true "x"`},
		{"/users/" + tid + "/suspend", `{"note":"s"}`, `suspend celal258@gmail.com ` + tid + ` "s"`},
		{"/users/" + tid + "/unsuspend", `{}`, `unsuspend celal258@gmail.com ` + tid + ` ""`},
	}
	for _, tc := range cases {
		f := &fakeModeration{}
		code, body := adminDo(t, newModerationApp(f), "POST", "/api/admin"+tc.path, tc.body)
		if code != 200 || strings.TrimSpace(body) != "{}" {
			t.Errorf("%s: %d %s", tc.path, code, body)
		}
		if len(f.calls) != 1 || f.calls[0] != tc.want {
			t.Errorf("%s: calls %v, want %s", tc.path, f.calls, tc.want)
		}
	}
}

func TestAdminModeration_ErrorMapping(t *testing.T) {
	cases := []struct {
		err  error
		code int
		want string
	}{
		{social.ErrNotFound, 404, `"NOT_FOUND"`},
		{social.ErrNoOpenReports, 409, `"code":"NO_OPEN_REPORTS"`},
		{social.ErrTargetPresent, 409, `"code":"TARGET_PRESENT"`},
		{social.ErrTargetDeleted, 409, `"code":"TARGET_DELETED"`},
		{fmt.Errorf("%w: x", social.ErrValidation), 400, `"details":{"note":"invalid"}`},
		{errors.New("boom"), 500, `SERVICE_ERROR`},
	}
	for _, tc := range cases {
		code, body := adminDo(t, newModerationApp(&fakeModeration{err: tc.err}), "POST", "/api/admin/reports/publication/"+tid+"/dismiss", `{}`)
		if code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%v: %d %s", tc.err, code, body)
		}
		if tc.code == 409 && !strings.Contains(body, `"details":{}`) {
			t.Errorf("409 body lacks empty details: %s", body)
		}
	}
}

func TestAdminModeration_BadInputs(t *testing.T) {
	f := &fakeModeration{}
	app := newModerationApp(f)
	for path, want := range map[string]int{
		"/api/admin/reports/video/" + tid + "/dismiss":             404,
		"/api/admin/reports/profile/" + tid + "/remove":            400,
		"/api/admin/reports/publication/" + tid + "/profile-clean": 400,
		"/api/admin/reports/video/" + tid + "/profile-clean":       404,
	} {
		if code, body := adminDo(t, app, "POST", path, `{"resetUsername":false}`); code != want {
			t.Errorf("%s: %d %s", path, code, body)
		}
	}
	if code, _ := adminDo(t, app, "POST", "/api/admin/reports/profile/"+tid+"/profile-clean", `{}`); code != 400 {
		t.Errorf("missing resetUsername: %d", code)
	}
	if code, _ := adminDo(t, app, "POST", "/api/admin/users/"+tid+"/suspend", `{"bogus":1}`); code != 400 {
		t.Errorf("unknown key: %d", code)
	}
	if len(f.calls) != 0 {
		t.Errorf("service called: %v", f.calls)
	}
}

func TestAdminModeration_ListAndDetail(t *testing.T) {
	f := &fakeModeration{page: &social.ReportGroupPage{Groups: []social.ReportGroup{}, OpenCount: 2}}
	app := newModerationApp(f)
	code, body := adminDo(t, app, "GET", "/api/admin/reports", "")
	if code != 200 || !strings.Contains(body, `"openCount":2`) || f.calls[0] != "groups open " {
		t.Errorf("default list: %d %s %v", code, body, f.calls)
	}
	if code, _ := adminDo(t, app, "GET", "/api/admin/reports?status=closed&cursor=abc", ""); code != 200 || f.calls[1] != "groups closed abc" {
		t.Errorf("closed list: %d %v", code, f.calls)
	}
	if code, body := adminDo(t, app, "GET", "/api/admin/reports?status=all", ""); code != 400 || !strings.Contains(body, `"status":"invalid"`) {
		t.Errorf("bad status: %d %s", code, body)
	}
	bad := newModerationApp(&fakeModeration{err: fmt.Errorf("%w: cursor", social.ErrValidation)})
	if code, body := adminDo(t, bad, "GET", "/api/admin/reports?cursor=zz", ""); code != 400 || !strings.Contains(body, `"cursor":"invalid"`) {
		t.Errorf("bad cursor: %d %s", code, body)
	}
	if code, _ := adminDo(t, app, "GET", "/api/admin/reports/publication/"+tid, ""); code != 200 {
		t.Errorf("detail: %d", code)
	}
	if code, _ := adminDo(t, app, "GET", "/api/admin/reports/video/"+tid, ""); code != 404 {
		t.Errorf("detail bad type: %d", code)
	}
	nf := newModerationApp(&fakeModeration{err: social.ErrNotFound})
	if code, _ := adminDo(t, nf, "GET", "/api/admin/reports/publication/"+tid, ""); code != 404 {
		t.Errorf("detail not found: %d", code)
	}
}

func TestAdminModeration_UserModeration(t *testing.T) {
	app := newModerationApp(&fakeModeration{})
	if code, body := adminDo(t, app, "GET", "/api/admin/users/"+tid+"/moderation", ""); code != 200 || !strings.Contains(body, `"log":[]`) {
		t.Errorf("view: %d %s", code, body)
	}
	nf := newModerationApp(&fakeModeration{err: social.ErrNotFound})
	if code, _ := adminDo(t, nf, "GET", "/api/admin/users/zz/moderation", ""); code != 404 {
		t.Errorf("bad id: %d", code)
	}
}

func TestAdminModeration_RoutesOnlyWhenWired(t *testing.T) {
	app := newAdminApp(&fakeCampaigns{}, &fakeAdmin{})
	if code, _ := adminDo(t, app, "GET", "/api/admin/reports", ""); code != 404 {
		t.Errorf("unwired route answered %d", code)
	}
}
