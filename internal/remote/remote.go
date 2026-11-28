// Package remote is the client side of distributed Aheadloop: the
// client configuration that selects standalone or remote operation, an
// mTLS connection to the central server, and a client that speaks the
// local API to the CLI, agent hooks and the console adapter while doing
// the client's part of remote verification: it captures the workspace,
// uploads only missing content, registers the snapshot and only then asks
// the server. The client never executes checks and needs no Docker.
//
// It never falls back to local execution: when the server cannot be
// reached the call fails (and gates are reported as not verified).
package remote

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/pki"
	"github.com/mihnk/aheadloop/internal/protocol"
)

// Modes.
const (
	ModeStandalone = "standalone"
	ModeRemote     = "remote"
)

// ClientConfig is client.json. Paths are relative to its directory.
type ClientConfig struct {
	Mode       string `json:"mode"`   // standalone | remote (explicit)
	Server     string `json:"server"` // https://host:port
	CA         string `json:"ca"`
	Cert       string `json:"cert"`
	Key        string `json:"key"`
	ServerName string `json:"server_name,omitempty"` // TLS name, if it differs from the URL host

	path string
}

// ConfigPath is where the client configuration is read from:
// $AHEADLOOP_CLIENT_CONFIG, else <home>/client.json.
func ConfigPath(home string) string {
	if p := os.Getenv("AHEADLOOP_CLIENT_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(home, "client.json")
}

// LoadClientConfig reads a client configuration. found is false when the
// file does not exist (standalone, the default).
func LoadClientConfig(name string) (cfg ClientConfig, found bool, err error) {
	if abs, aerr := filepath.Abs(name); aerr == nil {
		name = abs // relative paths inside resolve against an absolute directory
	}
	b, err := os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, false, nil
	}
	if err != nil {
		return cfg, true, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, true, fmt.Errorf("%s: %w", name, err)
	}
	cfg.path = name
	switch cfg.Mode {
	case ModeStandalone:
		return cfg, true, nil
	case ModeRemote:
	default:
		return cfg, true, fmt.Errorf("%s: mode must be %q or %q", name, ModeStandalone, ModeRemote)
	}
	u, err := url.Parse(cfg.Server)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return cfg, true, fmt.Errorf("%s: server must be an https:// URL", name)
	}
	dir := filepath.Dir(name)
	for _, p := range []*string{&cfg.CA, &cfg.Cert, &cfg.Key} {
		if *p == "" {
			return cfg, true, fmt.Errorf("%s: ca, cert and key are required in remote mode", name)
		}
		if !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	return cfg, true, nil
}

// Path returns where the configuration was read from.
func (c ClientConfig) Path() string { return c.path }

// UnavailableError: the server could not be reached. It matches
// api.ErrUnavailable so callers treat it as "not verified", never as a
// result.
type UnavailableError struct {
	Server string
	Err    error
}

func (e *UnavailableError) Error() string {
	return fmt.Sprintf("the Aheadloop server %s is not reachable (%v); nothing was verified", e.Server, e.Err)
}

// Is matches api.ErrUnavailable.
func (e *UnavailableError) Is(target error) bool { return target == api.ErrUnavailable }

// Conn is an authenticated connection to the server.
type Conn struct {
	base   string
	server string
	hc     *http.Client
}

// Dial prepares a connection (no network traffic yet).
func Dial(cfg ClientConfig) (*Conn, error) {
	u, _ := url.Parse(cfg.Server)
	name := cfg.ServerName
	if name == "" {
		name = u.Hostname()
	}
	tc, err := pki.ClientTLS(cfg.CA, cfg.Cert, cfg.Key, name)
	if err != nil {
		return nil, fmt.Errorf("client credential: %w", err)
	}
	return NewConn(cfg.Server, tc), nil
}

// NewConn uses an explicit TLS configuration (tests).
func NewConn(server string, tc *tls.Config) *Conn {
	tr := &http.Transport{TLSClientConfig: tc, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second,
		DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext, TLSHandshakeTimeout: 10 * time.Second,
		ResponseHeaderTimeout: 0, ForceAttemptHTTP2: true}
	return &Conn{base: strings.TrimRight(server, "/"), server: server, hc: &http.Client{Transport: tr}}
}

// Server is the server URL.
func (c *Conn) Server() string { return c.server }

func (c *Conn) send(req *http.Request) (*http.Response, error) {
	req.Header.Set(protocol.ClientHeader, protocol.ClientV1)
	resp, err := c.hc.Do(req)
	if err != nil {
		if req.Context().Err() != nil {
			return nil, req.Context().Err()
		}
		var te *tls.CertificateVerificationError
		if errors.As(err, &te) {
			return nil, fmt.Errorf("the server's certificate is not trusted (%v): check the ca of the client configuration", te.Err)
		}
		return nil, &UnavailableError{Server: c.server, Err: err}
	}
	return resp, nil
}

func decodeError(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var e api.Error
	if json.Unmarshal(b, &e) != nil || e.Message == "" {
		e = api.Error{Code: api.CodeInternal, Message: fmt.Sprintf("server returned HTTP %d", resp.StatusCode)}
	}
	return &e
}

// Do sends a JSON request; out may be nil, or *string for text.
func (c *Conn) Do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.send(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return decodeError(resp)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return &UnavailableError{Server: c.server, Err: err}
	}
	if out == nil {
		return nil
	}
	if s, ok := out.(*string); ok {
		*s = string(b)
		return nil
	}
	return json.Unmarshal(b, out)
}

// DoRaw posts a raw body and decodes a JSON reply.
func (c *Conn) DoRaw(ctx context.Context, method, path string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.send(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return decodeError(resp)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
}

// Put uploads an object body of exactly size bytes.
func (c *Conn) Put(ctx context.Context, path string, body io.Reader, size int64) error {
	if size == 0 {
		body = http.NoBody // a zero length with a body would be sent as "unknown" (chunked)
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", c.base+path, body)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := c.send(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return decodeError(resp)
	}
	io.Copy(io.Discard, resp.Body)
	return nil
}

// Get downloads a body (the caller closes it).
func (c *Conn) Get(ctx context.Context, path string) (io.ReadCloser, int64, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", c.base+path, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := c.send(req)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		return nil, 0, decodeError(resp)
	}
	return resp.Body, resp.ContentLength, nil
}

// Ping checks reachability and authentication.
func (c *Conn) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return c.Do(ctx, "GET", "/v1/whoami", nil, nil)
}

// IsAuth reports whether err is an authentication or authorization refusal.
func IsAuth(err error) bool {
	var e *api.Error
	return errors.As(err, &e) && (e.Code == protocol.CodeUnauthenticated || e.Code == protocol.CodeForbidden)
}
