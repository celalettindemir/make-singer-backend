package identity

import (
	"net/http"
	"net/url"
	"path"
	"strings"
)

// basePath returns the path part of the issuer URL without a trailing
// slash: "https://makesinger.devcel.app/auth" gives "/auth" and a root
// issuer such as "https://op.example" gives "". The OP serves every page
// and endpoint under this path, because the reverse proxy does not strip it.
func basePath(issuer string) string {
	u, err := url.Parse(issuer)
	if err != nil {
		return ""
	}
	return strings.TrimRight(u.Path, "/")
}

// issuerOrigin returns scheme://host of the issuer URL without any path, or
// "" if the issuer cannot be parsed.
func issuerOrigin(issuer string) string {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// withBase prefixes a root-relative path with the base path.
func withBase(base, p string) string { return base + p }

// sessionCookiePath is the Path of the session cookie: the whole OP surface
// (/authorize, /login, /signup, /link), so the base path itself, or "/" for
// a root issuer. Scoping it to the base keeps it away from other apps on the
// same host.
func sessionCookiePath(base string) string {
	if base == "" {
		return "/"
	}
	return base
}

// serveUnderBase serves h below the base path. Anything that is not under
// base+"/" answers 404: "/auth" itself, "/authx" and "/authorize" would
// otherwise reach the mux with a stripped path and be redirected to a root
// path of another app. Unclean paths under the prefix ("/auth//login",
// "/auth/a/../x") also answer 404 rather than the mux's clean-path redirect,
// whose Location would drop the prefix. An empty base returns h unchanged.
func serveUnderBase(base string, h http.Handler) http.Handler {
	if base == "" {
		return h
	}
	stripped := http.StripPrefix(base, h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if !strings.HasPrefix(p, base+"/") || !isCleanPath(p) {
			http.NotFound(w, r)
			return
		}
		stripped.ServeHTTP(w, r)
	})
}

// isCleanPath reports whether p is already in the form path.Clean would
// give it (a trailing slash is allowed).
func isCleanPath(p string) bool {
	c := path.Clean(p)
	if strings.HasSuffix(p, "/") && c != "/" {
		c += "/"
	}
	return c == p
}
