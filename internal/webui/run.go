package webui

// Launching the UI process: one per Aheadloop home. A second `aheadloop ui`
// finds the running one through its owner-only control socket and asks it
// for a fresh one-time sign-in link instead of starting another server.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// RunOptions configure Launch.
type RunOptions struct {
	Run       string // $AHEADLOOP_HOME/run (control socket and lock)
	Port      int
	DevOrigin string
	Assets    fs.FS
	Version   string
	Binary    string
	Upstream  Upstream
	// Remote: the central server URL when the upstream is a remote
	// client (the browser still talks only to this loopback adapter).
	Remote string
	Logger *log.Logger
	Out    io.Writer
	// Open opens a URL in the browser; nil: print only.
	Open func(url string) error
	// Ready, if set, is called with the listening address and first link.
	Ready func(addr, link string)
}

func (o RunOptions) control() string { return filepath.Join(o.Run, "ui.sock") }
func (o RunOptions) lock() string    { return filepath.Join(o.Run, "ui.lock") }

// ErrNoAssets is returned when no built UI is available.
var ErrNoAssets = errors.New("this aheadloop binary was built without the web UI; build it with `make build-ui`, or serve a local build with `aheadloop ui --assets frontend/dist`")

// Existing asks a running UI process for a new sign-in link.
func Existing(run string) (string, bool) {
	c := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", filepath.Join(run, "ui.sock"))
	}}}
	resp, err := c.Post("http://ui/v1/link", "application/json", nil)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	var v struct {
		Link string `json:"link"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&v) != nil || v.Link == "" {
		return "", false
	}
	return v.Link, true
}

// Launch runs the UI server until ctx ends.
func Launch(ctx context.Context, o RunOptions) error {
	if o.Out == nil {
		o.Out = io.Discard
	}
	if err := os.MkdirAll(o.Run, 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(o.lock(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("another `aheadloop ui` is starting or running for this home but did not answer; stop it and retry")
	}
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(o.Port)))
	if err != nil {
		return fmt.Errorf("cannot listen on 127.0.0.1:%d (%v); choose another port with --port", o.Port, err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	s := New(Options{Port: port, DevOrigin: o.DevOrigin, Upstream: o.Upstream, Version: o.Version, Binary: o.Binary, Assets: o.Assets, Logger: o.Logger, Remote: o.Remote})
	if !s.HasAssets() && o.DevOrigin == "" {
		ln.Close()
		return ErrNoAssets
	}
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	if o.DevOrigin != "" {
		base = o.DevOrigin // sign in through the dev server so its origin gets the cookie
	}
	link := func() string { return base + "/#login=" + s.NewCode() }

	// Control socket (owner-only): lets a second `aheadloop ui` get a link.
	os.Remove(o.control())
	old := syscall.Umask(0o177)
	cl, err := net.Listen("unix", o.control())
	syscall.Umask(old)
	if err != nil {
		ln.Close()
		return err
	}
	cm := http.NewServeMux()
	cm.HandleFunc("POST /v1/link", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"link": link()})
	})
	csrv := &http.Server{Handler: cm, ReadHeaderTimeout: 3 * time.Second}
	go csrv.Serve(cl)
	defer func() {
		csrv.Close()
		os.Remove(o.control())
	}()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.Start(ctx)
	first := link()
	fmt.Fprintf(o.Out, "Aheadloop UI on %s (loopback only; read-only)\n", base)
	fmt.Fprintf(o.Out, "Sign-in link (one-time, valid 2 minutes):\n  %s\n", first)
	fmt.Fprintln(o.Out, "Run `aheadloop ui` again for a new link. Ctrl-C stops the UI (the daemon keeps running).")
	if o.Ready != nil {
		o.Ready(ln.Addr().String(), first)
	}
	if o.Open != nil {
		if err := o.Open(first); err != nil {
			fmt.Fprintf(o.Out, "could not open a browser (%v); open the link above\n", err)
		}
	}
	return s.Serve(ctx, ln)
}
