package identity

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

const testPrefix = "/auth"

func TestBasePath_FromIssuer(t *testing.T) {
	cases := []struct{ issuer, want string }{
		{"https://makesinger.devcel.app/auth", "/auth"},
		{"https://makesinger.devcel.app/auth/", "/auth"},
		{"https://op.example", ""},
		{"https://op.example/", ""},
		{"http://localhost:8001", ""},
	}
	for _, c := range cases {
		if got := basePath(c.issuer); got != c.want {
			t.Errorf("basePath(%q) = %q, want %q", c.issuer, got, c.want)
		}
	}
}

func TestSessionCookiePath(t *testing.T) {
	if got := sessionCookiePath(""); got != "/" {
		t.Errorf("root issuer cookie path = %q, want /", got)
	}
	if got := sessionCookiePath("/auth"); got != "/auth" {
		t.Errorf("prefixed cookie path = %q, want /auth", got)
	}
}

func TestUpstreamRedirectURI_UnderBasePath(t *testing.T) {
	f := &FederationPages{issuer: "https://makesinger.devcel.app/auth"}
	want := "https://makesinger.devcel.app/auth/federation/google/callback"
	if got := f.upstreamRedirectURI("google"); got != want {
		t.Errorf("upstreamRedirectURI = %q, want %q", got, want)
	}
}

func TestServer_UnderAuthPrefix_DiscoveryAndPages(t *testing.T) {
	o := setupTestServerAt(t, highLimits(), false, fakeOPConfig{}, testPrefix)
	c := newBrowser(t)

	resp := mustGet(t, c, o.issuer+"/.well-known/openid-configuration")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("discovery status = %d", resp.StatusCode)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(readBody(t, resp)), &doc); err != nil {
		t.Fatalf("discovery body: %v", err)
	}
	if doc["issuer"] != o.issuer {
		t.Errorf("issuer = %v, want %q", doc["issuer"], o.issuer)
	}
	checked := 0
	for k, v := range doc {
		s, ok := v.(string)
		if !ok || (!strings.HasSuffix(k, "_endpoint") && k != "jwks_uri") {
			continue
		}
		checked++
		if !strings.HasPrefix(s, o.issuer+"/") {
			t.Errorf("%s = %q does not start with %q", k, s, o.issuer+"/")
		}
	}
	if checked < 4 {
		t.Errorf("only %d endpoints checked in the discovery document", checked)
	}

	if got := mustGet(t, c, o.baseURL+"/.well-known/openid-configuration").StatusCode; got != http.StatusNotFound {
		t.Errorf("unprefixed discovery status = %d, want 404", got)
	}
	if got := mustGet(t, c, o.baseURL+"/login?authRequestID=x").StatusCode; got != http.StatusNotFound {
		t.Errorf("unprefixed /login status = %d, want 404", got)
	}
	if got := mustGet(t, c, o.issuer+"/login?authRequestID=x").StatusCode; got == http.StatusNotFound {
		t.Errorf("prefixed /login status = 404")
	}
}

func highLimits() RateLimitConfig {
	return RateLimitConfig{LoginIPPerMin: 1000, LoginEmailPerHour: 1000, SignupIPPerHour: 1000}
}

var (
	actionPattern = regexp.MustCompile(`(?:action|href)="([^"]*)"`)
)

// assertInternalLinksPrefixed checks every action/href in an HTML body that
// is a root-relative path.
func assertInternalLinksPrefixed(t *testing.T, page, body string) {
	t.Helper()
	found := 0
	for _, m := range actionPattern.FindAllStringSubmatch(body, -1) {
		link := m[1]
		if !strings.HasPrefix(link, "/") {
			continue
		}
		found++
		if !strings.HasPrefix(link, testPrefix+"/") {
			t.Errorf("%s: link %q is not under %s/", page, link, testPrefix)
		}
	}
	if found == 0 {
		t.Errorf("%s: no internal link found, the check would be vacuous", page)
	}
}

// assertCookiePaths checks every Set-Cookie of a response.
func assertCookiePaths(t *testing.T, resp *http.Response) {
	t.Helper()
	for _, ck := range resp.Cookies() {
		if ck.Path != testPrefix && ck.Path != testPrefix+"/federation" {
			t.Errorf("cookie %q has Path=%q, want %s or %s/federation",
				ck.Name, ck.Path, testPrefix, testPrefix)
		}
	}
}

// assertLocationPrefixed checks a Location header that is a path.
func assertLocationPrefixed(t *testing.T, resp *http.Response) {
	t.Helper()
	loc := resp.Header.Get("Location")
	if loc == "" {
		return
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("Location %q: %v", loc, err)
	}
	if u.Host == "" && u.Scheme == "" && !strings.HasPrefix(u.Path, testPrefix+"/") {
		t.Errorf("relative Location %q is not under %s/", loc, testPrefix)
	}
}

func TestServer_UnderAuthPrefix_FlowLocationsAndCookies(t *testing.T) {
	o := setupTestServerAt(t, highLimits(), true, fakeOPConfig{}, testPrefix)
	o.createTestUser(t, "onek@ornek.com", "dogruSifre12")
	verifier, challenge := pkceS256(t)
	c := newBrowser(t)

	resp := mustGet(t, c, o.authorizeURL(challenge, "S256"))
	assertLocationPrefixed(t, resp)
	assertCookiePaths(t, resp)
	if len(resp.Cookies()) == 0 {
		t.Fatal("/authorize wrote no session cookie")
	}
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if loc.Path != testPrefix+pathLogin {
		t.Fatalf("login Location path = %q, want %q", loc.Path, testPrefix+pathLogin)
	}
	id := loc.Query().Get("authRequestID")
	if id == "" {
		t.Fatal("no authRequestID")
	}

	form := mustGet(t, c, o.baseURL+resp.Header.Get("Location"))
	if form.StatusCode != http.StatusOK {
		t.Fatalf("login form status = %d", form.StatusCode)
	}
	body := readBody(t, form)
	assertInternalLinksPrefixed(t, "login", body)
	if !strings.Contains(body, `action="/auth/login"`) ||
		!strings.Contains(body, `href="/auth/federation/google/start?`) {
		t.Errorf("login page misses the prefixed form action or provider button")
	}
	csrf := flowCSRFPattern.FindStringSubmatch(body)
	if csrf == nil {
		t.Fatal("no CSRF token in the login form")
	}

	signup := mustGet(t, c, o.issuer+pathSignup+"?authRequestID="+url.QueryEscape(id))
	if signup.StatusCode != http.StatusOK {
		t.Fatalf("signup form status = %d", signup.StatusCode)
	}
	assertInternalLinksPrefixed(t, "signup", readBody(t, signup))

	post := o.submitLogin(t, c, id, csrf[1], "onek@ornek.com", "dogruSifre12")
	assertLocationPrefixed(t, post)
	assertCookiePaths(t, post)
	if post.StatusCode != http.StatusFound {
		t.Fatalf("POST /login status = %d", post.StatusCode)
	}
	callback := post.Header.Get("Location")
	if !strings.HasPrefix(callback, o.issuer+"/authorize/callback") {
		t.Fatalf("callback Location = %q, want under %s/authorize/callback", callback, o.issuer)
	}

	cb := mustGet(t, c, callback)
	assertCookiePaths(t, cb)
	code := extractCode(t, cb)
	if code == "" {
		t.Fatalf("no code at the client redirect URI, Location %q", cb.Header.Get("Location"))
	}
	if !strings.HasPrefix(cb.Header.Get("Location"), testRedirectURI) {
		t.Errorf("code was not delivered to %s: %q", testRedirectURI, cb.Header.Get("Location"))
	}
	if status, token := o.exchangeToken(t, code, verifier); status != http.StatusOK {
		t.Fatalf("token status = %d, body: %v", status, token)
	}
}

func TestServer_UnderAuthPrefix_FederationStartRedirect(t *testing.T) {
	o := setupTestServerAt(t, highLimits(), true, fakeOPConfig{Email: "fed@ornek.com", EmailVerified: true, Sub: "g-1"}, testPrefix)
	_, challenge := pkceS256(t)
	c := newBrowser(t)

	req, _ := http.NewRequest(http.MethodGet, o.authorizeURL(challenge, "S256")+"&provider=google", nil)
	req.Header.Set(headerFetchSite, "none")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	assertCookiePaths(t, resp)
	start, _ := url.Parse(resp.Header.Get("Location"))
	if start.Path != testPrefix+"/federation/google/start" {
		t.Fatalf("hint Location path = %q, want %s/federation/google/start", start.Path, testPrefix)
	}

	startResp := mustGet(t, c, o.baseURL+resp.Header.Get("Location"))
	assertCookiePaths(t, startResp)
	var fedCookie *http.Cookie
	for _, ck := range startResp.Cookies() {
		if ck.Name == cookieNameFederation {
			fedCookie = ck
		}
	}
	if fedCookie == nil || fedCookie.Path != testPrefix+"/federation" {
		t.Fatalf("federation cookie = %+v, want Path=%s/federation", fedCookie, testPrefix)
	}
	upstream := o.upstreams[providerGoogle]
	up := mustGet(t, c, startResp.Header.Get("Location"))
	want := o.issuer + "/federation/google/callback"
	upstream.mu.Lock()
	got := upstream.lastAuthorize.Get("redirect_uri")
	upstream.mu.Unlock()
	if got != want {
		t.Fatalf("upstream redirect_uri = %q, want %q", got, want)
	}

	// Complete the round trip: upstream -> callback -> authorize/callback -> code.
	next := up
	for hop := 0; hop < 6 && next.StatusCode == http.StatusFound; hop++ {
		l := next.Header.Get("Location")
		if strings.HasPrefix(l, testRedirectURI) {
			break
		}
		assertLocationPrefixed(t, next)
		assertCookiePaths(t, next)
		if strings.HasPrefix(l, "/") {
			l = o.baseURL + l
		}
		next = mustGet(t, c, l)
	}
	if extractCode(t, next) == "" {
		t.Fatalf("federation flow did not end with a code, last status %d, Location %q",
			next.StatusCode, next.Header.Get("Location"))
	}
}

func TestPages_LinkAndConflictUnderPrefix(t *testing.T) {
	f := &FederationPages{base: testPrefix}
	rec := httptest.NewRecorder()
	f.renderLink(rec, http.StatusOK, PendingLink{Email: "a@b.c", CSRF: "x"}, "p1", "")
	assertInternalLinksPrefixed(t, "link", rec.Body.String())
	rec = httptest.NewRecorder()
	f.renderConflict(rec, "id1", "a@b.c", []string{providerGoogle})
	assertInternalLinksPrefixed(t, "conflict", rec.Body.String())
}

func TestServeUnderBase_OnlyBasePrefixIsServed(t *testing.T) {
	var gotPath string
	inner := http.NewServeMux()
	inner.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusOK)
	})
	h := serveUnderBase("/auth", inner)

	cases := []struct {
		path     string
		want     int
		wantPath string
	}{
		{"/auth/login", http.StatusOK, "/login"},
		{"/auth/", http.StatusOK, "/"},
		{"/auth", http.StatusNotFound, ""},
		{"/authx", http.StatusNotFound, ""},
		{"/authorize", http.StatusNotFound, ""},
		{"/", http.StatusNotFound, ""},
		{"/login", http.StatusNotFound, ""},
		{"/auth//login", http.StatusNotFound, ""},
		{"/auth/a/../login", http.StatusNotFound, ""},
	}
	for _, c := range cases {
		gotPath = ""
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "http://x", nil)
		req.URL.Path = c.path
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: status = %d, want %d (Location %q)", c.path, rec.Code, c.want, rec.Header().Get("Location"))
		}
		if loc := rec.Header().Get("Location"); loc != "" {
			t.Errorf("%s: unexpected redirect to %q", c.path, loc)
		}
		if c.want == http.StatusOK && gotPath != c.wantPath {
			t.Errorf("%s: inner saw %q, want %q", c.path, gotPath, c.wantPath)
		}
	}
}

func TestServeUnderBase_RootIssuerUnchanged(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusTeapot) })
	rec := httptest.NewRecorder()
	serveUnderBase("", inner).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/anything", nil))
	if rec.Code != http.StatusTeapot {
		t.Errorf("root issuer status = %d, want pass-through", rec.Code)
	}
}

func TestServer_UnderAuthPrefix_EndSessionDefaultRedirect(t *testing.T) {
	o := setupTestServerAt(t, highLimits(), false, fakeOPConfig{}, testPrefix)
	c := newBrowser(t)

	resp := mustGet(t, c, o.issuer+"/end_session")
	loc := resp.Header.Get("Location")
	want := o.baseURL + "/"
	if loc != want {
		t.Errorf("end_session default Location = %q (status %d), want %q", loc, resp.StatusCode, want)
	}
}

func TestIssuerOrigin(t *testing.T) {
	cases := []struct{ issuer, want string }{
		{"https://makesinger.devcel.app/auth", "https://makesinger.devcel.app"},
		{"http://localhost:8001", "http://localhost:8001"},
		{"", ""},
	}
	for _, c := range cases {
		if got := issuerOrigin(c.issuer); got != c.want {
			t.Errorf("issuerOrigin(%q) = %q, want %q", c.issuer, got, c.want)
		}
	}
}
