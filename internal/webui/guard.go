package webui

// Request guards of the browser-facing adapter. Loopback binding alone is
// not a security boundary: any local process and any web page the user
// visits can send requests to 127.0.0.1. These guards reject requests that
// do not come from the Aheadloop UI's own origin (DNS rebinding, cross-site
// and cross-origin requests from other local servers) before
// authentication is even considered. See docs/architecture/WEB_ADAPTER.md.

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// origins computes the accepted Host header values and origins for a
// listening port, plus an optional explicitly allowed development origin.
type origins struct {
	hosts   map[string]bool // accepted Host header values
	origins map[string]bool // accepted Origin header values
}

func newOrigins(port int, devOrigin string) origins {
	o := origins{hosts: map[string]bool{}, origins: map[string]bool{}}
	p := strconv.Itoa(port)
	for _, h := range []string{"127.0.0.1", "localhost", "[::1]"} {
		o.hosts[h+":"+p] = true
		o.origins["http://"+h+":"+p] = true
	}
	if devOrigin != "" {
		u, _ := url.Parse(devOrigin)
		o.hosts[u.Host] = true
		o.origins[devOrigin] = true
	}
	return o
}

// ValidDevOrigin accepts only http origins on a loopback host with an
// explicit port (for the Vite development server).
func ValidDevOrigin(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return false
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil || port == "" {
		return false
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return false
	}
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// guard rejects requests that could not have come from the UI's own origin.
func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w.Header(), strings.HasPrefix(r.URL.Path, "/api/"))
		// DNS rebinding: a page on attacker.example that resolves to
		// 127.0.0.1 still sends Host: attacker.example.
		if !s.org.hosts[strings.ToLower(r.Host)] {
			apiError(w, http.StatusMisdirectedRequest, "invalid_host", "this server only answers to its loopback address")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && !(r.Method == http.MethodPost && (r.URL.Path == authPath || r.URL.Path == signOutPath)) {
			apiError(w, http.StatusMethodNotAllowed, "method_not_allowed", "the browser API is read-only")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") {
			// Fetch metadata (sent by current browsers): only same-origin
			// requests and direct navigation reach the API.
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				apiError(w, http.StatusForbidden, "cross_origin", "cross-origin requests are not allowed")
				return
			}
			if o := r.Header.Get("Origin"); o != "" && !s.org.origins[o] {
				apiError(w, http.StatusForbidden, "cross_origin", "cross-origin requests are not allowed")
				return
			}
			if r.URL.RawQuery != "" && hasCredentialParam(r) {
				apiError(w, http.StatusBadRequest, "bad_request", "credentials are never accepted in query strings")
				return
			}
			if r.Method == http.MethodPost {
				// Browsers always send Origin on POST; requiring it and a
				// JSON content type (which forces a CORS preflight that
				// this server never answers) rules out form-based CSRF.
				if r.Header.Get("Origin") == "" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
					apiError(w, http.StatusForbidden, "cross_origin", "missing origin or content type")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// hasCredentialParam reports query parameters that look like credentials.
// They are rejected (not ignored) so a link that leaks a token is visible.
func hasCredentialParam(r *http.Request) bool {
	for k := range r.URL.Query() {
		switch strings.ToLower(k) {
		case "token", "access_token", "auth", "authorization", "bearer", "code", "login":
			return true
		}
	}
	return false
}

// securityHeaders apply to every response. The CSP allows only same-origin
// scripts (no inline script), so injected markup cannot execute; inline
// styles are allowed because the UI's component library sets style
// attributes.
func securityHeaders(h http.Header, api bool) {
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), clipboard-read=()")
	if api {
		h.Set("Cache-Control", "no-store")
	}
}
