// Package api holds the daemon's local HTTP/JSON protocol (served on a Unix
// domain socket) and a client for it.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"syscall"
	"time"
)

// Error codes returned by the daemon.
const (
	CodeNotFound     = "not_found"
	CodeInvalid      = "invalid"
	CodeQueueFull    = "queue_full"
	CodeSessionEnded = "session_ended"
	CodeStopping     = "stopping"
	CodeStorage      = "storage_unavailable" // the change could not be made durable
	CodeInternal     = "internal"
	CodePolicy       = "policy_not_approved"
	CodeLimit        = "limit"
	CodeProvenance   = "source_rejected" // a CI snapshot is not exactly the claimed commit
)

// Error is the error body.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"error"`
}

func (e *Error) Error() string { return e.Message }

// ErrUnavailable means no daemon is listening.
var ErrUnavailable = errors.New("aheadloop daemon is not running (start it with: aheadloop daemon start)")

// ErrSocketDenied means the socket exists but connecting is not permitted.
var ErrSocketDenied = errors.New("permission denied connecting to the aheadloop daemon socket (a sandbox may block it; run the command outside the sandbox)")

// Client talks to the daemon socket.
type Client struct {
	Socket string
	http   *http.Client
}

// NewClient returns a client for a socket path.
func NewClient(socket string) *Client {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}, DisableKeepAlives: true}
	return &Client{Socket: socket, http: &http.Client{Transport: tr}}
}

// Do sends a request; out may be nil.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://aheadloop"+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		var ne *net.OpError
		if errors.As(err, &ne) && ctx.Err() == nil {
			if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES) {
				// The daemon may well be running: something (often an
				// agent sandbox) denies access to its socket.
				return fmt.Errorf("%w: %s", ErrSocketDenied, c.Socket)
			}
			return ErrUnavailable
		}
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var e Error
		if json.Unmarshal(b, &e) != nil || e.Message == "" {
			e = Error{Code: CodeInternal, Message: fmt.Sprintf("daemon returned HTTP %d", resp.StatusCode)}
		}
		return &e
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

// Ping checks reachability quickly.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return c.Do(ctx, "GET", "/v1/status", nil, nil)
}

// Query builds a query string.
func Query(kv ...string) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			v.Set(kv[i], kv[i+1])
		}
	}
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}

// SessionEnd body.
type SessionEnd struct {
	CancelPending bool `json:"cancel_pending"`
}

// WaitBody body.
type WaitBody struct {
	Checks         []string `json:"checks,omitempty"`
	All            bool     `json:"all,omitempty"`
	Kind           string   `json:"kind,omitempty"`
	Correlation    string   `json:"correlation,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
}

// ShutdownBody body.
type ShutdownBody struct {
	DrainSeconds int `json:"drain_seconds,omitempty"`
}

// FindBody body.
type FindBody struct {
	Provider        string `json:"provider"`
	ProviderSession string `json:"provider_session"`
	Workspace       string `json:"workspace"`
}

// WatchBody body.
type WatchBody struct {
	Session        string `json:"session"`
	Token          int64  `json:"token"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

// ExportBody exports an artifact to a new absolute path.
type ExportBody struct {
	Output string `json:"output"`
}

// PruneBody selects a dry run.
type PruneBody struct {
	DryRun bool `json:"dry_run,omitempty"`
}

// GateBody body.
type GateBody struct {
	Session  string `json:"session"`
	Snapshot string `json:"snapshot,omitempty"`
	Request  string `json:"request,omitempty"` // evaluate one request
	Wait     bool   `json:"wait,omitempty"`
	Quiet    bool   `json:"quiet,omitempty"` // observers; no event
	// Observe (observers only): stat-validated workspace identity,
	// labelled as a non-authoritative observation.
	Observe        bool `json:"observe,omitempty"`
	TimeoutSeconds int  `json:"timeout_seconds,omitempty"`
}
