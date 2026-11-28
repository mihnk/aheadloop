package webui

// Browser authentication. The `aheadloop ui` process mints a
// one-time sign-in code and opens http://127.0.0.1:PORT/#login=CODE. The page
// removes the fragment from the address bar immediately, posts the code
// (fragments are never sent to servers) to /api/v1/auth and receives a
// session token in the JSON response. The page keeps the token in memory
// only and sends it as "Authorization: Bearer"; the live event stream is
// read with fetch so it carries the same header.
//
// Why not a cookie: HTTP cookies are not isolated by port, so a
// cookie set by 127.0.0.1:7420 is also sent to every other service on
// 127.0.0.1 (any port), which could log or replay it. A token held by the
// page's JavaScript is protected by the same-origin policy, which does
// include the port: no other origin can read it, and the browser never
// attaches it on its own. The server never sets a cookie and ignores any.
// Tokens are bound to the Host they were issued for. Closing or reloading
// the tab discards the token (sign in again with `aheadloop ui`).
//
// Codes are single-use and expire after two minutes; credentials never
// appear in URLs (other than the one-time fragment), query strings or logs.
// A new code can be minted through the UI process's owner-only control
// socket (another `aheadloop ui` invocation does that). Nothing here
// protects against code running as the same OS user (SECURITY_MODEL.md).

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	authPath       = "/api/v1/auth"
	signOutPath    = "/api/v1/auth/signout"
	codeTTL        = 2 * time.Minute
	sessionTTL     = 12 * time.Hour
	maxCodes       = 16
	maxSessions    = 32
	maxAuthFailure = 20 // per minute, then 429
)

type auth struct {
	mu       sync.Mutex
	now      func() time.Time
	codes    map[[32]byte]time.Time   // hash -> expiry
	sessions map[[32]byte]sessionInfo // hash -> session
	fails    []time.Time
}

type sessionInfo struct {
	expires time.Time
	host    string // the Host the token was issued for
}

func newAuth(now func() time.Time) *auth {
	return &auth{now: now, codes: map[[32]byte]time.Time{}, sessions: map[[32]byte]sessionInfo{}}
}

func secret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hash(s string) [32]byte { return sha256.Sum256([]byte(s)) }

// expire drops expired entries (mu held).
func (a *auth) expire() {
	now := a.now()
	for k, t := range a.codes {
		if !now.Before(t) {
			delete(a.codes, k)
		}
	}
	for k, si := range a.sessions {
		if !now.Before(si.expires) {
			delete(a.sessions, k)
		}
	}
}

// NewCode mints a one-time sign-in code.
func (a *auth) NewCode() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expire()
	for len(a.codes) >= maxCodes { // bounded: drop the oldest
		var oldest [32]byte
		var t time.Time
		for k, v := range a.codes {
			if t.IsZero() || v.Before(t) {
				oldest, t = k, v
			}
		}
		delete(a.codes, oldest)
	}
	c := secret()
	a.codes[hash(c)] = a.now().Add(codeTTL)
	return c
}

// redeem consumes a code and returns a new session token for host.
func (a *auth) redeem(code, host string) (string, time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.expire()
	h := hash(code)
	if _, ok := a.codes[h]; !ok || code == "" {
		return "", time.Time{}, false
	}
	delete(a.codes, h)
	for len(a.sessions) >= maxSessions {
		var oldest [32]byte
		var t time.Time
		for k, v := range a.sessions {
			if t.IsZero() || v.expires.Before(t) {
				oldest, t = k, v.expires
			}
		}
		delete(a.sessions, oldest)
	}
	tok := secret()
	exp := a.now().Add(sessionTTL)
	a.sessions[hash(tok)] = sessionInfo{expires: exp, host: strings.ToLower(host)}
	return tok, exp, true
}

// bearer returns the token of an "Authorization: Bearer" header.
func bearer(r *http.Request) string {
	v := r.Header.Get("Authorization")
	const p = "Bearer "
	if len(v) <= len(p) || !strings.EqualFold(v[:len(p)], p) {
		return ""
	}
	return strings.TrimSpace(v[len(p):])
}

// valid accepts only a bearer token issued for this Host. Cookies and query
// parameters are never consulted.
func (a *auth) valid(r *http.Request) bool {
	tok := bearer(r)
	if tok == "" || len(tok) > 128 {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	si, ok := a.sessions[hash(tok)]
	return ok && a.now().Before(si.expires) && si.host == strings.ToLower(r.Host)
}

// revoke ends a session (sign out).
func (a *auth) revoke(r *http.Request) {
	if tok := bearer(r); tok != "" {
		a.mu.Lock()
		delete(a.sessions, hash(tok))
		a.mu.Unlock()
	}
}

// throttled records a failure and reports whether the limit is exceeded.
func (a *auth) throttled(fail bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	kept := a.fails[:0]
	for _, t := range a.fails {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	a.fails = kept
	if fail {
		a.fails = append(a.fails, now)
	}
	return len(a.fails) > maxAuthFailure
}

func (s *Server) handleAuth(w http.ResponseWriter, r *http.Request) {
	if s.auth.throttled(false) {
		apiError(w, http.StatusTooManyRequests, "throttled", "too many failed sign-in attempts; wait a minute")
		return
	}
	var in struct {
		Code string `json:"code"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		apiError(w, http.StatusBadRequest, "bad_request", "expected {\"code\": \"...\"}")
		return
	}
	tok, exp, ok := s.auth.redeem(in.Code, r.Host)
	if !ok {
		s.auth.throttled(true)
		apiError(w, http.StatusUnauthorized, "invalid_code", "the sign-in link is invalid, used or expired; run `aheadloop ui` for a new one")
		return
	}
	// The token travels only in this same-origin response body (no CORS
	// headers are ever sent, so no other origin can read it) and is never
	// set as a cookie.
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Aheadloop-UI-API", "1")
	json.NewEncoder(w).Encode(map[string]any{"token": tok, "expires_at": exp.UTC().Format(time.RFC3339)})
}

func (s *Server) handleSignOut(w http.ResponseWriter, r *http.Request) {
	s.auth.revoke(r)
	w.WriteHeader(http.StatusNoContent)
}

// requireAuth protects the data API.
func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.auth.valid(r) {
			apiError(w, http.StatusUnauthorized, "unauthorized", "sign in through the link printed by `aheadloop ui`")
			return
		}
		next.ServeHTTP(w, r)
	})
}
