package identity

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// countingUserStore counts UserStore calls. It is there to prove the claim
// "a rejected POST NEVER REACHED PASSWORD VERIFICATION": if the counter does
// not stay at zero, the rejection happened after the user store.
type countingUserStore struct {
	inner        UserStore
	mu           sync.Mutex
	byEmailCalls int
	createCalls  int
}

func (s *countingUserStore) Create(ctx context.Context, email, name, password string) (*User, error) {
	s.mu.Lock()
	s.createCalls++
	s.mu.Unlock()
	return s.inner.Create(ctx, email, name, password)
}

func (s *countingUserStore) ByEmail(ctx context.Context, email string) (*User, error) {
	s.mu.Lock()
	s.byEmailCalls++
	s.mu.Unlock()
	return s.inner.ByEmail(ctx, email)
}

// ByID is not counted: it is not used in the page flow, it is delegated directly.
func (s *countingUserStore) ByID(ctx context.Context, id string) (*User, error) {
	return s.inner.ByID(ctx, id)
}

func (s *countingUserStore) Delete(ctx context.Context, id string) error {
	return s.inner.Delete(ctx, id)
}

func (s *countingUserStore) counts() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byEmailCalls, s.createCalls
}

// fakeCompleter is the in-memory equivalent of RequestCompleter. It records
// which request was bound to which user, and implements MarkDone's "a second
// call does NOT overwrite Subject" contract exactly (the real one lives in
// request.go and is measured in the Redis test).
type fakeCompleter struct {
	mu    sync.Mutex
	bound map[string]string
	amrs  map[string][]string
	Err   error
}

func newFakeCompleter() *fakeCompleter {
	return &fakeCompleter{bound: map[string]string{}, amrs: map[string][]string{}}
}

func (t *fakeCompleter) MarkDone(_ context.Context, id string, userID string, amr []string) error {
	if t.Err != nil {
		return t.Err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if existing, exists := t.bound[id]; exists {
		if existing == userID {
			return nil
		}
		return ErrRequestAlreadyCompleted
	}
	t.bound[id] = userID
	t.amrs[id] = append([]string(nil), amr...)
	return nil
}

func (t *fakeCompleter) subject(id string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.bound[id]
}

func (t *fakeCompleter) amrFor(id string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.amrs[id]
}

type pagesEnv struct {
	pages     *Pages
	users     *countingUserStore
	sessions  *FakeSessionStore
	completer *fakeCompleter
}

func newTestPages(t *testing.T) *pagesEnv {
	t.Helper()
	users := &countingUserStore{inner: NewFakeUserStore()}
	sessionList := NewFakeSessionStore()
	doneBy := newFakeCompleter()
	// The real callback URL comes from op.AuthCallbackURL; a fixed address is
	// enough in the test because what is measured is the login logic.
	callback := func(_ context.Context, id string) string { return "/bitti?id=" + id }
	// secure=false: there is no TLS in the test; a Secure cookie could be sent in
	// httptest too, but we imitate the local development behavior.
	return &pagesEnv{
		pages:     NewPages(users, doneBy, sessionList, callback, false),
		users:     users,
		sessions:  sessionList,
		completer: doneBy,
	}
}

var csrfPattern = regexp.MustCompile(`name="csrf" value="([^"]*)"`)

// bindTestSession imitates what the /authorize leg does: it binds the given
// authRequestID to the CALLING browser and returns the cookie.
//
// In production ONLY /authorize does this (Pages.WrapAuthorize);
// GET /login and GET /signup DO NOT MINT a binding. The tests take that path
// too: first the binding, then the form.
func bindTestSession(t *testing.T, env *pagesEnv, id string, existing *http.Cookie) *http.Cookie {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/authorize", nil)
	if existing != nil {
		r.AddCookie(existing)
	}
	if err := env.pages.BindSession(w, r, id); err != nil {
		t.Fatalf("BindSession: %v", err)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieNameSession && c.Value != "" {
			return c
		}
	}
	t.Fatal("BindSession did not give a session cookie")
	return nil
}

// openForm imitates a browser starting the flow with /authorize and then
// opening the form with GET; it returns (session cookie, CSRF token).
func openForm(t *testing.T, env *pagesEnv, path, id string) (*http.Cookie, string) {
	t.Helper()
	cookie := bindTestSession(t, env, id, nil)
	return cookie, showForm(t, env, path, id, cookie)
}

// showForm opens the GET form with an existing cookie and returns the CSRF
// token in the form.
func showForm(t *testing.T, env *pagesEnv, path, id string, cookie *http.Cookie) string {
	t.Helper()
	w := formRequest(env, path, id, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("could not open the form: status = %d", w.Code)
	}
	matches := csrfPattern.FindStringSubmatch(w.Body.String())
	if matches == nil || matches[1] == "" {
		t.Fatal("no CSRF token in the form")
	}
	return matches[1]
}

// formRequest calls GET /login or GET /signup with the given cookie (may be
// nil).
func formRequest(env *pagesEnv, path, id string, cookie *http.Cookie) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, path+"?authRequestID="+url.QueryEscape(id), nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if path == pathLogin {
		env.pages.Login(w, r)
	} else {
		env.pages.Signup(w, r)
	}
	return w
}

// postForm does a form POST with the given cookie (may be nil).
func postForm(env *pagesEnv, path string, form url.Values, cookie *http.Cookie) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	if path == pathLogin {
		env.pages.Login(w, r)
	} else {
		env.pages.Signup(w, r)
	}
	return w
}

func TestLogin_ShowsForm(t *testing.T) {
	env := newTestPages(t)
	cookie := bindTestSession(t, env, "abc", nil)
	w := formRequest(env, pathLogin, "abc", cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{`name="email"`, `name="password"`, `name="authRequestID"`, `name="csrf"`, "abc"} {
		if !strings.Contains(body, want) {
			t.Errorf("page does not contain %q", want)
		}
	}
}

// While setting up the binding, /authorize must give the browser an HttpOnly +
// SameSite=Lax session cookie; this cookie is the flow's only binding point.
func TestWrapAuthorize_SetsSessionCookie(t *testing.T) {
	env := newTestPages(t)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/authorize", nil)
	if err := env.pages.BindSession(w, r, "abc"); err != nil {
		t.Fatalf("BindSession: %v", err)
	}
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieNameSession {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("no session cookie")
	}
	if !cookie.HttpOnly {
		t.Error("cookie is not HttpOnly")
	}
	if cookie.SameSite != http.SameSiteLaxMode {
		t.Errorf("SameSite = %v, want Lax", cookie.SameSite)
	}
	if cookie.Path != "/" {
		t.Errorf("Path = %q, want /", cookie.Path)
	}
	// 32 bytes -> 43 characters in base64 raw url.
	if len(cookie.Value) < 43 {
		t.Errorf("cookie value is %d characters, 32 bytes of entropy were expected", len(cookie.Value))
	}
	// The binding must have been written to the store.
	binding, err := env.sessions.ReadSession(context.Background(), cookie.Value)
	if err != nil {
		t.Fatalf("ReadSession: %v", err)
	}
	csrf, isBound := binding.CSRFFor("abc")
	if !isBound {
		t.Fatalf("authRequestID was not bound, entry count = %d", len(binding.Entries))
	}
	if csrf == "" {
		t.Error("no CSRF token in the binding")
	}
}

// C1 (re-review finding): GET /login and GET /signup DO NOT MINT a binding.
// On a GET that comes without a binding (or with a cookie bound to another
// id) the form is NOT EVEN shown. This closes the root of the exploit
// "the attacker gets a binding in their own browser and sends the link to
// the victim".
func TestFormGet_WithoutBindingRejected(t *testing.T) {
	for _, path := range []string{pathLogin, pathSignup} {
		t.Run(path, func(t *testing.T) {
			env := newTestPages(t)

			// (a) No cookie at all.
			w := formRequest(env, path, "istek-A", nil)
			if w.Code != http.StatusForbidden {
				t.Errorf("GET status without cookie = %d, want 403", w.Code)
			}
			if strings.Contains(w.Body.String(), `name="csrf"`) {
				t.Error("the rejected GET showed the form")
			}
			if len(w.Result().Cookies()) != 0 {
				t.Error("the rejected GET wrote a cookie (a binding was minted)")
			}

			// (b) A cookie bound to ANOTHER request.
			cookieB := bindTestSession(t, env, "istek-B", nil)
			w = formRequest(env, path, "istek-A", cookieB)
			if w.Code != http.StatusForbidden {
				t.Errorf("GET status with a cookie bound to another id = %d, want 403", w.Code)
			}
			if strings.Contains(w.Body.String(), `name="csrf"`) {
				t.Error("the form was shown with a mismatched cookie")
			}

			// (c) A forged cookie value.
			w = formRequest(env, path, "istek-A", &http.Cookie{Name: cookieNameSession, Value: "uydurma"})
			if w.Code != http.StatusForbidden {
				t.Errorf("GET status with a made-up cookie = %d, want 403", w.Code)
			}

			// (d) NEGATIVE CONTROL: with the right binding the form REALLY opens, so
			// the 403s above come from the binding.
			cookieA := bindTestSession(t, env, "istek-A", nil)
			w = formRequest(env, path, "istek-A", cookieA)
			if w.Code != http.StatusOK {
				t.Fatalf("GET status with a bound cookie = %d, want 200", w.Code)
			}
			if !strings.Contains(w.Body.String(), `name="csrf"`) {
				t.Error("the form was not shown with a bound cookie")
			}
		})
	}
}

// PARALLEL FLOW (unit level): if two separate auth requests are started with
// the same cookie BOTH must stay bound. When the binding was moved to
// /authorize, if the "single id" model had been kept the second
// /authorize would overwrite the first and the first tab would get 403. Its
// end-to-end counterpart is in flow_test.go.
func TestBindSession_TwoParallelRequestsSameCookie(t *testing.T) {
	env := newTestPages(t)
	cookie := bindTestSession(t, env, "istek-1", nil)
	cookie2 := bindTestSession(t, env, "istek-2", cookie)
	if cookie2.Value != cookie.Value {
		t.Fatalf("second /authorize changed the cookie value: %q -> %q", cookie.Value, cookie2.Value)
	}
	binding, err := env.sessions.ReadSession(context.Background(), cookie2.Value)
	if err != nil {
		t.Fatalf("ReadSession: %v", err)
	}
	for _, id := range []string{"istek-1", "istek-2"} {
		if _, isBound := binding.CSRFFor(id); !isBound {
			t.Errorf("%s is not in the binding", id)
		}
	}
	// The forms of both tabs must be openable.
	for _, id := range []string{"istek-1", "istek-2"} {
		if w := formRequest(env, pathLogin, id, cookie2); w.Code != http.StatusOK {
			t.Errorf("%s form status = %d, want 200", id, w.Code)
		}
	}
}

// The set must not grow WITHOUT BOUND (bloat surface): when the upper bound is
// exceeded the OLDEST entry drops and the newest remain.
func TestBindSession_EnforcesMaxBindings(t *testing.T) {
	env := newTestPages(t)
	var cookie *http.Cookie
	total := maxSessionBindings + 3
	for i := 0; i < total; i++ {
		cookie = bindTestSession(t, env, "istek-"+strconv.Itoa(i), cookie)
	}
	binding, err := env.sessions.ReadSession(context.Background(), cookie.Value)
	if err != nil {
		t.Fatalf("ReadSession: %v", err)
	}
	if len(binding.Entries) != maxSessionBindings {
		t.Fatalf("entry count = %d, want %d", len(binding.Entries), maxSessionBindings)
	}
	// The oldest entries must have dropped and the newest must remain.
	if _, isBound := binding.CSRFFor("istek-0"); isBound {
		t.Error("the upper limit was exceeded but the oldest entry did not drop")
	}
	if _, isBound := binding.CSRFFor("istek-" + strconv.Itoa(total-1)); !isBound {
		t.Error("the newest entry dropped")
	}
}

// If the issuer is https the cookie must be Secure; it must not be with
// http:// local development (otherwise the browser never stores the cookie
// and the flow breaks).
func TestSessionCookie_SecureFollowsIssuerScheme(t *testing.T) {
	for _, d := range []struct {
		name   string
		secure bool
	}{{"https", true}, {"http-yerel", false}} {
		t.Run(d.name, func(t *testing.T) {
			s := NewPages(NewFakeUserStore(), newFakeCompleter(), NewFakeSessionStore(),
				func(_ context.Context, id string) string { return "/bitti?id=" + id }, d.secure)
			w := httptest.NewRecorder()
			if err := s.BindSession(w, httptest.NewRequest(http.MethodGet, "/authorize", nil), "abc"); err != nil {
				t.Fatalf("BindSession: %v", err)
			}
			cookieList := w.Result().Cookies()
			if len(cookieList) == 0 {
				t.Fatal("no cookie")
			}
			if cookieList[0].Secure != d.secure {
				t.Errorf("Secure = %v, want %v", cookieList[0].Secure, d.secure)
			}
		})
	}
}

// The login page is meaningless without an authRequestID; the form must not be shown.
func TestLogin_MissingAuthRequestIDRejected(t *testing.T) {
	env := newTestPages(t)
	w := httptest.NewRecorder()
	env.pages.Login(w, httptest.NewRequest(http.MethodGet, pathLogin, nil))
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400 (authRequestID missing)", w.Code)
	}
}

// C1: if there is NO cookie POST /login is rejected and the user store is
// NEVER TOUCHED (i.e. password verification is not reached).
func TestLogin_NoCookieRejectedBeforePasswordCheck(t *testing.T) {
	env := newTestPages(t)
	if _, err := env.users.Create(t.Context(), "kurban@ornek.com", "K", "dogruSifre12"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	beforeByEmail, beforeCreate := env.users.counts()

	form := url.Values{
		"email": {"kurban@ornek.com"}, "password": {"dogruSifre12"},
		"authRequestID": {"abc"}, fieldCSRF: {"ne-olursa"},
	}
	w := postForm(env, pathLogin, form, nil)

	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (a POST without a cookie must be rejected)", w.Code)
	}
	afterByEmail, afterCreate := env.users.counts()
	if afterByEmail != beforeByEmail || afterCreate != beforeCreate {
		t.Errorf("user store was touched (ByEmail %d->%d, Create %d->%d); the rejection happened AFTER the password check",
			beforeByEmail, afterByEmail, beforeCreate, afterCreate)
	}
	if w.Header().Get("Location") != "" {
		t.Error("the rejected POST returned a redirect")
	}
}

// C1: a POST with ANOTHER browser's cookie + ANOTHER authRequestID is
// rejected. An attacker must not be able to carry the cookie of their own auth
// request and make the victim's request complete (or the reverse).
func TestLogin_OtherAuthRequestIDRejected(t *testing.T) {
	env := newTestPages(t)
	if _, err := env.users.Create(t.Context(), "kurban@ornek.com", "K", "dogruSifre12"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	// Browser B opens a session for "istek-B".
	cookieB, csrfB := openForm(t, env, pathLogin, "istek-B")
	beforeByEmail, _ := env.users.counts()

	// With the same cookie, try to complete ANOTHER auth request (istek-A).
	form := url.Values{
		"email": {"kurban@ornek.com"}, "password": {"dogruSifre12"},
		"authRequestID": {"istek-A"}, fieldCSRF: {csrfB},
	}
	w := postForm(env, pathLogin, form, cookieB)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (the id bound to the cookie does not match the form id)", w.Code)
	}
	if afterByEmail, _ := env.users.counts(); afterByEmail != beforeByEmail {
		t.Error("password check was reached with a mismatched id")
	}
	if env.completer.subject("istek-A") != "" {
		t.Error("request-A was bound to a user")
	}
}

// C1: an undefined/forged cookie value is rejected too (there is no binding in
// the store).
func TestLogin_ForgedCookieRejected(t *testing.T) {
	env := newTestPages(t)
	form := url.Values{
		"email": {"a@ornek.com"}, "password": {"x"},
		"authRequestID": {"abc"}, fieldCSRF: {"y"},
	}
	w := postForm(env, pathLogin, form, &http.Cookie{Name: cookieNameSession, Value: "uydurma-deger"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
}

// C1: it is rejected if the CSRF token is missing or wrong.
func TestLogin_MissingOrWrongCSRFRejected(t *testing.T) {
	env := newTestPages(t)
	if _, err := env.users.Create(t.Context(), "kurban@ornek.com", "K", "dogruSifre12"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	cookie, csrf := openForm(t, env, pathLogin, "istek-1")

	for _, d := range []struct {
		name  string
		token string
	}{
		{"missing", ""},
		{"wrong", csrf + "x"},
		{"other-random", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"},
	} {
		t.Run(d.name, func(t *testing.T) {
			beforeByEmail, _ := env.users.counts()
			form := url.Values{
				"email": {"kurban@ornek.com"}, "password": {"dogruSifre12"},
				"authRequestID": {"istek-1"}, fieldCSRF: {d.token},
			}
			w := postForm(env, pathLogin, form, cookie)
			if w.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", w.Code)
			}
			if afterByEmail, _ := env.users.counts(); afterByEmail != beforeByEmail {
				t.Error("CSRF rejection happened after the password check")
			}
		})
	}
}

// C1 happy path: with a valid cookie + matching authRequestID + correct CSRF
// the login WORKS and the flow returns to the callback.
func TestLogin_ValidCookieWorks(t *testing.T) {
	env := newTestPages(t)
	users, err := env.users.Create(t.Context(), "kurban@ornek.com", "K", "dogruSifre12")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	cookie, csrf := openForm(t, env, pathLogin, "istek-1")
	form := url.Values{
		"email": {"kurban@ornek.com"}, "password": {"dogruSifre12"},
		"authRequestID": {"istek-1"}, fieldCSRF: {csrf},
	}
	w := postForm(env, pathLogin, form, cookie)
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302. body: %s", w.Code, w.Body.String())
	}
	if location := w.Header().Get("Location"); location != "/bitti?id=istek-1" {
		t.Errorf("Location = %q", location)
	}
	if got := env.completer.subject("istek-1"); got != users.ID {
		t.Errorf("subject bound to the request = %q, want the user ID", got)
	}
	if got := env.completer.amrFor("istek-1"); !slices.Equal(got, []string{"pwd"}) {
		t.Errorf("amr = %v, want [pwd]", got)
	}
}

// Signup is subject to the same binding.
func TestSignup_NoCookieRejectedNoUserCreated(t *testing.T) {
	env := newTestPages(t)
	form := url.Values{
		"email": {"yeni@ornek.com"}, "name": {"Yeni"},
		"password": {"uzunSifre123"}, "authRequestID": {"abc"}, fieldCSRF: {"x"},
	}
	w := postForm(env, pathSignup, form, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
	if _, create := env.users.counts(); create != 0 {
		t.Error("a user was created in the rejected signup POST")
	}
}

// C1 extra finding: a second signup with the SAME authRequestID must NOT
// overwrite Subject. Even if every POST carries its own valid cookie/CSRF, a
// pending request must not be rebindable to a different identity until a code
// is produced.
func TestSignup_SecondSignupKeepsSubject(t *testing.T) {
	env := newTestPages(t)
	const id = "istek-1"

	signUp := func(email string) *httptest.ResponseRecorder {
		cookie, csrf := openForm(t, env, pathSignup, id)
		form := url.Values{
			"email": {email}, "name": {"K"}, "password": {"uzunSifre123"},
			"authRequestID": {id}, fieldCSRF: {csrf},
		}
		return postForm(env, pathSignup, form, cookie)
	}

	if w := signUp("birinci@ornek.com"); w.Code != http.StatusFound {
		t.Fatalf("first signup status = %d, want 302. body: %s", w.Code, w.Body.String())
	}
	firstSubject := env.completer.subject(id)
	if firstSubject == "" {
		t.Fatal("the first signup request did not bind")
	}
	// The signup POST is the FOURTH amr call site (page.go:586). The login
	// POST's assertion does NOT cover this line: it is a separate call and a
	// separate constant.
	if got := env.completer.amrFor(id); !slices.Equal(got, []string{"pwd"}) {
		t.Errorf("amr after signup = %v, want [pwd]", got)
	}

	w := signUp("ikinci@ornek.com")
	if w.Code == http.StatusFound {
		t.Error("second signup returned 302; the request can be bound again")
	}
	if last := env.completer.subject(id); last != firstSubject {
		t.Errorf("Subject was OVERWRITTEN: %q -> %q", firstSubject, last)
	}
}

// Enumeration leakage comes from DIFFERENT output for the SAME input
// depending on the account state. That is why here we do not compare TWO
// DIFFERENT emails but two account STATES with the SAME email (not
// registered at all / registered but wrong password). The output (status
// code, body, headers) must be exactly the same; otherwise an attacker can
// infer whether the account exists. Both attempts carry the SAME valid
// cookie/CSRF: otherwise both would stop at 403 and the test would be
// vacuous.
func TestLogin_FailureDoesNotRevealUserExistence(t *testing.T) {
	env := newTestPages(t)
	const email = "ayni@ornek.com"
	cookie, csrf := openForm(t, env, pathLogin, "istek-1")

	tryLogin := func() *httptest.ResponseRecorder {
		form := url.Values{
			"email": {email}, "password": {"yanlis"},
			"authRequestID": {"istek-1"}, fieldCSRF: {csrf},
		}
		return postForm(env, pathLogin, form, cookie)
	}

	// State A: there is no account with this email.
	a := tryLogin()

	// State B: the account exists, but the "wrong" password differs from the real
	// password; i.e. this branch also stays on the LOGIN-FAILED path.
	if _, err := env.users.Create(t.Context(), email, "V", "dogruSifre12"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	b := tryLogin()

	if a.Code != http.StatusUnauthorized {
		t.Fatalf("status A = %d, want %d (sign-in must fail; if 403 it stopped at the cookie binding)",
			a.Code, http.StatusUnauthorized)
	}
	if a.Code != b.Code {
		t.Fatalf("status codes differ: A=%d B=%d", a.Code, b.Code)
	}
	if a.Body.String() != b.Body.String() {
		t.Error("the two bodies differ; the existence of the account is leaked")
	}
	if !reflect.DeepEqual(a.Header(), b.Header()) {
		t.Error("the headers of the two responses differ; the existence of the account is leaked")
	}
}

// The page must escape user input; this is automatic because the template is
// produced with html/template, but it is tested against regression.
func TestPages_EscapeInput(t *testing.T) {
	env := newTestPages(t)
	bad := `"><script>alert(1)</script>`
	// The binding must be SET UP: otherwise GET stops at 403, the body is never
	// produced and the test becomes vacuous.
	cookie := bindTestSession(t, env, bad, nil)
	w := formRequest(env, pathLogin, bad, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (was the page really rendered?)", w.Code)
	}
	if strings.Contains(w.Body.String(), "<script>") {
		t.Error("input was not escaped, XSS is possible")
	}
	if !strings.Contains(w.Body.String(), "&lt;script&gt;") {
		t.Error("escaped <script> is not in the body; the input may not be reflected at all")
	}
}

// On a failed login the entered email is echoed back into the form (this
// does NOT leak enumeration, because the attacker already sees the value they
// typed). But this echo opens an XSS surface; here we directly measure that
// html/template escapes it.
func TestLogin_EchoedEmailEscaped(t *testing.T) {
	env := newTestPages(t)
	cookie, csrf := openForm(t, env, pathLogin, "istek-1")
	bad := `"><script>alert(1)</script>`
	form := url.Values{
		"email": {bad}, "password": {"yanlis"},
		"authRequestID": {"istek-1"}, fieldCSRF: {csrf},
	}
	w := postForm(env, pathLogin, form, cookie)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401 (was the form really processed?)", w.Code)
	}

	body := w.Body.String()
	if strings.Contains(body, "<script>") {
		t.Error("raw <script> was found in the body, XSS is possible")
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Error("escaped <script> was not found in the body; the echo may not be visible at all")
	}
	if !strings.Contains(body, "&#34;") {
		t.Error("escaped double quote was not found in the body")
	}
}

func TestSignup_ShowsForm(t *testing.T) {
	env := newTestPages(t)
	cookie := bindTestSession(t, env, "abc", nil)
	w := formRequest(env, pathSignup, "abc", cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	for _, want := range []string{`name="email"`, `name="password"`, `name="name"`, `name="csrf"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("page does not contain %q", want)
		}
	}
}

// Signing up with an email in use must give the user an understandable error
// but must not be a 500.
func TestSignup_EmailInUse(t *testing.T) {
	env := newTestPages(t)
	if _, err := env.users.Create(t.Context(), "var@ornek.com", "V", "dogruSifre12"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	cookie, csrf := openForm(t, env, pathSignup, "istek-1")
	form := url.Values{
		"email": {"var@ornek.com"}, "name": {"Yeni"},
		"password": {"baskaSifre12"}, "authRequestID": {"istek-1"}, fieldCSRF: {csrf},
	}
	w := postForm(env, pathSignup, form, cookie)
	if w.Code != http.StatusConflict {
		t.Errorf("status = %d, want 409 (email in use)", w.Code)
	}
}

// ---- /authorize/callback leg ----

// callbackRequest calls /authorize/callback with the given cookie.
func callbackRequest(env *pagesEnv, id string, cookie *http.Cookie) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/authorize/callback?id="+url.QueryEscape(id), nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	env.pages.Callback(w, r)
	return w
}

// delegateSpy stands in for the library handler: was it called?
type delegateSpy struct{ called bool }

func (d *delegateSpy) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	d.called = true
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("delege"))
}

// C1: /authorize/callback is REJECTED without a cookie and the library
// handler is NEVER reached (i.e. no code is produced).
func TestAuthorizeCallback_NoCookieRejected(t *testing.T) {
	env := newTestPages(t)
	spy := &delegateSpy{}
	env.pages.SetCallbackDelegate(spy)

	w := callbackRequest(env, "istek-1", nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
	if spy.called {
		t.Error("the request was delegated to the library's callback handler")
	}
}

// C1: callback is REJECTED with a cookie bound to another auth request.
func TestAuthorizeCallback_WrongCookieRejected(t *testing.T) {
	env := newTestPages(t)
	spy := &delegateSpy{}
	env.pages.SetCallbackDelegate(spy)
	cookie, _ := openForm(t, env, pathLogin, "istek-B")

	w := callbackRequest(env, "istek-A", cookie)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", w.Code)
	}
	if spy.called {
		t.Error("delegated with a mismatched cookie")
	}
}

// C1 happy path: with the right cookie the callback delegates to the library
// handler.
func TestAuthorizeCallback_ValidCookieDelegates(t *testing.T) {
	env := newTestPages(t)
	spy := &delegateSpy{}
	env.pages.SetCallbackDelegate(spy)
	cookie, _ := openForm(t, env, pathLogin, "istek-1")

	w := callbackRequest(env, "istek-1", cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	if !spy.called {
		t.Error("not delegated with the correct cookie")
	}
}

// The callback is meaningless without the id parameter.
func TestAuthorizeCallback_MissingIDRejected(t *testing.T) {
	env := newTestPages(t)
	spy := &delegateSpy{}
	env.pages.SetCallbackDelegate(spy)
	w := httptest.NewRecorder()
	env.pages.Callback(w, httptest.NewRequest(http.MethodGet, "/authorize/callback", nil))
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
	if spy.called {
		t.Error("delegated without an id")
	}
}

// A REAL PRODUCTION BUG (I4a): signup applies "strings.TrimSpace(email)" while
// login passed the form value RAW. A user who typed their email with leading
// or trailing whitespace could sign up (" x@y.com " -> "x@y.com" is stored),
// then when they tried to log in with the SAME input it could not be found
// and they got "E-posta veya sifre hatali": they had an account but could
// never get in with that input.
//
// This test measures that path end to end: SIGNUP with a padded email, then
// LOGIN with both the PADDED and the UNPADDED input.
func TestLogin_WorksAfterSignupWithPaddedEmail(t *testing.T) {
	const password = "gecerliSifre12"
	const padded = "  bosluk@ornek.com  "
	const unpadded = "bosluk@ornek.com"

	env := newTestPages(t)

	// Signup: padded input.
	cookie, csrf := openForm(t, env, pathSignup, "istek-kayit")
	w := postForm(env, pathSignup, url.Values{
		"authRequestID": {"istek-kayit"},
		fieldCSRF:       {csrf},
		"email":         {padded},
		"name":          {"Bosluk Kullanici"},
		"password":      {password},
	}, cookie)
	if w.Code != http.StatusFound {
		t.Fatalf("signup status = %d, want 302 (body: %s)", w.Code, w.Body.String())
	}

	// The stored value must be normalized.
	registered, err := env.users.ByEmail(context.Background(), unpadded)
	if err != nil {
		t.Fatalf("could not find the registered user: %v", err)
	}
	if registered.Email != unpadded {
		t.Errorf("stored email = %q, want %q", registered.Email, unpadded)
	}

	// Login: both inputs must WORK.
	for _, input := range []string{padded, unpadded, "  BOSLUK@ORNEK.COM "} {
		t.Run("sign-in input="+strconv.Quote(input), func(t *testing.T) {
			id := "istek-giris-" + input
			cookie, csrf := openForm(t, env, pathLogin, id)
			w := postForm(env, pathLogin, url.Values{
				"authRequestID": {id},
				fieldCSRF:       {csrf},
				"email":         {input},
				"password":      {password},
			}, cookie)
			if w.Code != http.StatusFound {
				t.Errorf("sign-in status = %d, want 302 (body: %s)", w.Code, w.Body.String())
			}
		})
	}

	// NEGATIVE CONTROL: the fix must not turn into "every password passes".
	// A wrong password must still get 401, i.e. the 302s above are thanks to
	// normalization, not thanks to a loosened verification.
	cookie, csrf = openForm(t, env, pathLogin, "istek-yanlis")
	w = postForm(env, pathLogin, url.Values{
		"authRequestID": {"istek-yanlis"},
		fieldCSRF:       {csrf},
		"email":         {padded},
		"password":      {"yanlisSifre12"},
	}, cookie)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("wrong password status = %d, want 401", w.Code)
	}
}

// ---- Login-CSRF: cross-site navigation at /authorize ----

// wrapAuthorize imitates the production /authorize leg: instead of the
// library handler it puts a handler that writes a 302 to the login page and
// wraps it with Pages.WrapAuthorize. If fetchSite is passed empty, the
// Sec-Fetch-Site header is NOT ADDED AT ALL (an old/non-browser client).
func wrapAuthorize(env *pagesEnv, fetchSite, id string, cookie *http.Cookie) *httptest.ResponseRecorder {
	libHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", pathLogin+"?authRequestID="+url.QueryEscape(id))
		w.WriteHeader(http.StatusFound)
	})
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/authorize?client_id=makesinger-mobile", nil)
	if fetchSite != "" {
		r.Header.Set(headerFetchSite, fetchSite)
		r.Header.Set(headerFetchMode, "navigate")
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	env.pages.WrapAuthorize(libHandler).ServeHTTP(w, r)
	return w
}

// isBound reads from the store whether the given cookie value is bound to
// the given authRequestID.
func isBound(t *testing.T, env *pagesEnv, session, id string) bool {
	t.Helper()
	binding, err := env.sessions.ReadSession(context.Background(), session)
	if err != nil {
		return false
	}
	_, exists := binding.CSRFFor(id)
	return exists
}

// LOGIN-CSRF: an /authorize that comes by cross-site navigation DOES NOT ADD
// A NEW BINDING to the victim's EXISTING cookie. The request the attacker
// prepared (carrying their own PKCE challenge) cannot enter the victim's set;
// the victim cannot do GET /login with that id (403) and the request CANNOT
// BE COMPLETED.
func TestWrapAuthorize_CrossSiteAddsNoBinding(t *testing.T) {
	env := newTestPages(t)
	// The victim's own legitimate flow: the cookie and binding are born here.
	victimCookie := bindTestSession(t, env, "mesru-1", nil)

	// The address the attacker prepared is opened in the victim's browser by a
	// cross-site top-level navigation.
	w := wrapAuthorize(env, fetchSiteCrossSite, "saldirgan-1", victimCookie)

	// The request itself goes to the library (a 302 is written): instead of
	// rejecting, only the binding is not set up.
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302 (the request must go to the library)", w.Code)
	}
	// The cookie must be UNTOUCHED: no new Set-Cookie.
	if cookieList := w.Result().Cookies(); len(cookieList) != 0 {
		t.Errorf("cross-site request wrote %d cookies, want 0", len(cookieList))
	}
	// The attacker's id must NOT have entered the victim's set.
	if isBound(t, env, victimCookie.Value, "saldirgan-1") {
		t.Fatal("the cross-site request ADDED a binding to the victim's set (login-CSRF is open)")
	}
	// The victim cannot open the form with that id: 403.
	if g := formRequest(env, pathLogin, "saldirgan-1", victimCookie); g.Code != http.StatusForbidden {
		t.Fatalf("GET /login status for the injected id = %d, want 403", g.Code)
	}
	// The victim's EXISTING binding must NOT BE BROKEN (we did not turn it into a DoS).
	if !isBound(t, env, victimCookie.Value, "mesru-1") {
		t.Error("the victim's existing binding disappeared")
	}
	if g := formRequest(env, pathLogin, "mesru-1", victimCookie); g.Code != http.StatusOK {
		t.Errorf("the victim's legitimate form status = %d, want 200", g.Code)
	}
}

// For every NON-cross-site fetch-metadata value the binding IS SET UP.
//
// "none": navigation the user started directly -- including a native app
// opening the system browser; OUR LEGITIMATE FLOW.
// "same-origin"/"same-site": navigation returning from our own pages.
// NO header: fail-open (rationale in the isCrossSite documentation).
func TestWrapAuthorize_NonCrossSiteBinds(t *testing.T) {
	for _, d := range []struct{ name, fetchSite string }{
		{"none-native-app", fetchSiteNone},
		{"same-origin", fetchSiteSameOrigin},
		{"same-site", fetchSiteSameSite},
		{"no-header-fail-open", ""},
	} {
		t.Run(d.name, func(t *testing.T) {
			env := newTestPages(t)
			w := wrapAuthorize(env, d.fetchSite, "istek-1", nil)
			if w.Code != http.StatusFound {
				t.Fatalf("status = %d, want 302", w.Code)
			}
			var session string
			for _, c := range w.Result().Cookies() {
				if c.Name == cookieNameSession {
					session = c.Value
				}
			}
			if session == "" {
				t.Fatal("no session cookie was given (no binding was set up)")
			}
			if !isBound(t, env, session, "istek-1") {
				t.Fatal("the binding was not written to the store")
			}
			// Happy path: the form must be openable.
			if g := formRequest(env, pathLogin, "istek-1", &http.Cookie{Name: cookieNameSession, Value: session}); g.Code != http.StatusOK {
				t.Fatalf("form status = %d, want 200", g.Code)
			}
		})
	}
}

// The buttons appear ONLY for configured providers: a user who clicked the
// button of a provider that does not exist would see a 404, because that
// endpoint's handler is never wired (see buildMux).
func TestLogin_ShowsOnlyConfiguredProviders(t *testing.T) {
	env := newTestPages(t)
	env.pages.SetFederationProviders([]string{providerGoogle})
	cookie := bindTestSession(t, env, "abc", nil)
	w := formRequest(env, pathLogin, "abc", cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "/federation/google/start") {
		t.Errorf("no configured google button:\n%s", body)
	}
	if !strings.Contains(body, "Google ile giris yap") {
		t.Errorf("no label on the google button:\n%s", body)
	}
	// "apple" must not appear AT ALL: neither the path nor the label.
	if strings.Contains(strings.ToLower(body), providerApple) {
		t.Errorf("an unconfigured apple passed on the page:\n%s", body)
	}
}

// The button link MUST CARRY the authRequestID: if it does not, the request to
// complete cannot be found on return. The value contains characters that
// REQUIRE URL escaping: if it were joined by hand in the template, the "&"
// inside would inject a foreign parameter into the query string.
func TestLogin_ButtonCarriesAuthRequestID(t *testing.T) {
	env := newTestPages(t)
	env.pages.SetFederationProviders([]string{providerGoogle})
	const id = "istek 1&yabanci=1"
	cookie := bindTestSession(t, env, id, nil)
	w := formRequest(env, pathLogin, id, cookie)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	pattern := regexp.MustCompile(`href="(/federation/google/start[^"]*)"`)
	matches := pattern.FindStringSubmatch(body)
	if matches == nil {
		t.Fatalf("google button link was not found:\n%s", body)
	}
	// The link is decoded the way the browser would see it: html/template's
	// attribute escaping is undone, then the URL is parsed.
	raw := html.UnescapeString(matches[1])
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("could not parse button link (%q): %v", raw, err)
	}
	if matched := u.Query().Get("authRequestID"); matched != id {
		t.Errorf("authRequestID = %q, want %q (raw: %q)", matched, id, raw)
	}
	if u.Query().Get("yabanci") != "" {
		t.Errorf("unescaped concatenation leaked a foreign parameter: %q", raw)
	}
}
