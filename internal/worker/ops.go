package worker

import (
	"context"
	"io"
	"log"
	"net"
	"net/http"
	"time"
)

// serveOps serves /healthz (the process serves HTTP) and /readyz (the
// worker is registered and its backend is healthy) for kubelet probes. No
// data and no other endpoint: the worker still exposes nothing else.
func (w *Worker) serveOps(ctx context.Context) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(rw http.ResponseWriter, r *http.Request) { io.WriteString(rw, "ok\n") })
	mux.HandleFunc("GET /readyz", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		ok := w.caps.Healthy && time.Since(w.lastOK) < 3*max(time.Duration(w.hb.Load()), time.Second)
		w.mu.Unlock()
		if !ok {
			http.Error(rw, "not ready", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(rw, "ok\n")
	})
	ln, err := net.Listen("tcp", w.cfg.OpsListen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go func() {
		<-ctx.Done()
		srv.Close()
	}()
	go srv.Serve(ln)
	return nil
}
