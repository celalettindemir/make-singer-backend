package identity

import (
	"net/http"
	"net/url"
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

// serveUnderBase serves h below the base path and answers 404 for anything
// outside it. An empty base returns h unchanged.
func serveUnderBase(base string, h http.Handler) http.Handler {
	if base == "" {
		return h
	}
	return http.StripPrefix(base, h)
}
