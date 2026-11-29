// Package webui is the browser-facing adapter of Aheadloop: it
// serves the compiled web UI and a narrow, read-only, versioned JSON API
// (aheadloop.ui/v1) on a loopback TCP port, and talks to the daemon over its
// owner-only Unix socket. It is not a proxy: every endpoint is an explicit
// mapping onto daemon reads, with bounded inputs and outputs. It never
// approves policies, starts or cancels verification, or administers the
// daemon. See docs/architecture/WEB_ADAPTER.md.
package webui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
)

// APIVersion is the browser API contract version.
const APIVersion = 1

// Upstream is the daemon client (api.Client satisfies it).
type Upstream interface {
	Do(ctx context.Context, method, path string, in, out any) error
}

// Options configure the adapter.
type Options struct {
	Port      int    // the listening port (Host and Origin checks use it)
	DevOrigin string // optional extra loopback origin (Vite dev server)
	Upstream  Upstream
	Version   string
	Binary    string
	Assets    fs.FS // the built web UI (index.html at the root); nil: none
	Logger    *log.Logger
	Now       func() time.Time
	// Poll is how often the live-update hub reads new daemon events.
	Poll time.Duration
	// Docker reports the Docker version (tests replace it).
	Docker func(ctx context.Context) (string, error)
	// Integrations inspects agent integrations (tests replace it).
	Integrations func(ctx context.Context, workspaces []string) any
	// Remote: the central server URL in remote mode ("" standalone).
	Remote string
}

// Server is the adapter.
type Server struct {
	o       Options
	org     origins
	auth    *auth
	hub     *hub
	sem     chan struct{} // bounds concurrent API work
	started time.Time
	cache   *cache
}

// Limits of the adapter.
const (
	maxConcurrent = 16
	maxResponse   = 8 << 20
	upstreamWait  = 10 * time.Second
)

// New creates the adapter.
func New(o Options) *Server {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logger == nil {
		o.Logger = log.New(nopWriter{}, "", 0)
	}
	if o.Poll <= 0 {
		o.Poll = 750 * time.Millisecond
	}
	if o.Docker == nil {
		o.Docker = dockerVersion
	}
	if o.Integrations == nil {
		o.Integrations = integrationsReport
	}
	s := &Server{o: o, org: newOrigins(o.Port, o.DevOrigin), auth: newAuth(o.Now), sem: make(chan struct{}, maxConcurrent),
		started: o.Now().UTC(), cache: newCache(o.Now)}
	s.hub = newHub(o.Upstream, o.Poll, o.Logger)
	return s
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }

// NewCode mints a one-time sign-in code.
func (s *Server) NewCode() string { return s.auth.NewCode() }

// HasAssets reports whether a built UI is available.
func (s *Server) HasAssets() bool {
	if s.o.Assets == nil {
		return false
	}
	_, err := fs.Stat(s.o.Assets, "index.html")
	return err == nil
}

// Start begins polling daemon events for live updates.
func (s *Server) Start(ctx context.Context) { go s.hub.run(ctx) }

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST "+authPath, s.handleAuth)
	m.Handle("POST "+signOutPath, s.requireAuth(http.HandlerFunc(s.handleSignOut)))
	data := http.NewServeMux()
	s.routes(data)
	m.Handle("/api/", s.requireAuth(s.limit(data)))
	m.HandleFunc("/", s.static)
	return s.guard(m)
}

// Serve serves on a listener until ctx ends.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	// WriteTimeout bounds every response to a browser that stops reading;
	// the event stream extends its own deadline before each write.
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 30 * time.Second,
		IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10, ErrorLog: s.o.Logger}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		s.hub.close()
		srv.Shutdown(sctx)
	}()
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// limit bounds concurrent API work (the stream holds no slot).
func (s *Server) limit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/stream" {
			next.ServeHTTP(w, r)
			return
		}
		select {
		case s.sem <- struct{}{}:
			defer func() { <-s.sem }()
			next.ServeHTTP(w, r)
		default:
			apiError(w, http.StatusServiceUnavailable, "busy", "too many concurrent requests; retry")
		}
	})
}

// static serves the built UI; unknown paths get index.html (client routes).
func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	if s.o.Assets == nil || !s.HasAssets() {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte("This aheadloop binary was built without the web UI.\nBuild it with: make build-ui (or serve a local build: aheadloop ui --assets frontend/dist)\n"))
		return
	}
	p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if p == "" {
		p = "index.html"
	}
	if fi, err := fs.Stat(s.o.Assets, p); err != nil || fi.IsDir() {
		p = "index.html"
	}
	if strings.HasPrefix(p, "assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable") // content-hashed names
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeFileFS(w, r, s.o.Assets, p)
}

// ---------- JSON helpers ----------

// envelope is the shape of every successful API response.
type envelope struct {
	API       string `json:"api"`
	FetchedAt string `json:"fetched_at"`
	Data      any    `json:"data"`
	Meta      any    `json:"meta,omitempty"`
}

func (s *Server) reply(w http.ResponseWriter, data, meta any) {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(envelope{API: "aheadloop.ui/v1", FetchedAt: s.o.Now().UTC().Format(time.RFC3339Nano), Data: data, Meta: meta}); err != nil {
		apiError(w, http.StatusInternalServerError, "internal", "could not encode the response")
		return
	}
	if buf.Len() > maxResponse {
		apiError(w, http.StatusInternalServerError, "too_large", "response exceeds the size bound; narrow the query")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Aheadloop-UI-API", "1")
	w.Write(buf.Bytes())
}

func apiError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Aheadloop-UI-API", "1")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": msg}})
}

// upstreamError maps a daemon error onto the browser API.
func upstreamError(w http.ResponseWriter, err error) {
	var ae *api.Error
	switch {
	case errors.Is(err, api.ErrUnavailable) && strings.Contains(err.Error(), "server"):
		apiError(w, http.StatusServiceUnavailable, "server_unavailable", err.Error())
	case errors.Is(err, api.ErrUnavailable):
		apiError(w, http.StatusServiceUnavailable, "daemon_unavailable", "the Aheadloop daemon is not running (start it with: aheadloop daemon start)")
	case errors.Is(err, api.ErrSocketDenied):
		apiError(w, http.StatusServiceUnavailable, "daemon_denied", "permission denied connecting to the daemon socket")
	case errors.As(err, &ae) && ae.Code == api.CodeNotFound:
		apiError(w, http.StatusNotFound, "not_found", "not found")
	case errors.As(err, &ae) && ae.Code == api.CodeInvalid:
		apiError(w, http.StatusBadRequest, "bad_request", ae.Message)
	case errors.As(err, &ae) && (ae.Code == "forbidden" || ae.Code == "unauthenticated"):
		// Remote mode: the server's authorization decides.
		apiError(w, http.StatusForbidden, "forbidden", ae.Message)
	case errors.Is(err, context.DeadlineExceeded):
		apiError(w, http.StatusGatewayTimeout, "daemon_timeout", "the daemon did not answer in time")
	default:
		apiError(w, http.StatusBadGateway, "daemon_error", "the daemon returned an error")
	}
}
