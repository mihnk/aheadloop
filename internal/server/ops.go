package server

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// startOps serves the operations endpoints on a separate plain-HTTP
// listener, so kubelet probes and Prometheus need no client certificate:
//
//   - /healthz: the process serves HTTP (liveness). No data.
//   - /readyz: the server accepts work: started, not stopping, and the
//     state store has not failed (readiness). No data.
//   - /metrics: Prometheus text format, only with the bearer token read from
//     metrics_token_file. Without a token file the endpoint is disabled
//     (404): infrastructure metrics are never served unauthenticated.
//
// Nothing else is reachable here: no API, no content, no administration.
func (s *Server) startOps() error {
	var token []byte
	if s.cfg.MetricsTokenFile != "" {
		b, err := os.ReadFile(s.cfg.MetricsTokenFile)
		if err != nil {
			return fmt.Errorf("metrics token: %w", err)
		}
		token = []byte(strings.TrimSpace(string(b)))
		if len(token) < 16 {
			return errors.New("metrics token: at least 16 characters are required")
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(rw http.ResponseWriter, r *http.Request) { io.WriteString(rw, "ok\n") })
	mux.HandleFunc("GET /readyz", func(rw http.ResponseWriter, r *http.Request) {
		if !s.ready.Load() || s.store.Err() != nil {
			http.Error(rw, "not ready", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(rw, "ok\n")
	})
	mux.HandleFunc("GET /metrics", func(rw http.ResponseWriter, r *http.Request) {
		if token == nil {
			http.NotFound(rw, r)
			return
		}
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), token) != 1 {
			rw.Header().Set("WWW-Authenticate", `Bearer realm="aheadloop-metrics"`)
			http.Error(rw, "unauthorized", http.StatusUnauthorized)
			return
		}
		rw.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		s.writeMetrics(rw)
	})
	ln, err := net.Listen("tcp", s.cfg.OpsListen)
	if err != nil {
		return fmt.Errorf("ops listener: %w", err)
	}
	s.ops = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go s.ops.Serve(ln)
	return nil
}
