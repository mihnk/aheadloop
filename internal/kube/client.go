package kube

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// In-cluster service account files.
const (
	saDir     = "/var/run/secrets/kubernetes.io/serviceaccount"
	maxObject = 8 << 20 // one API response
)

// Config locates the API server. In a Pod, InCluster fills it from the
// service account; outside, set Server, TokenFile and CAFile explicitly
// (development and tests). There is no kubeconfig support: the executor
// runs in the cluster it uses.
type Config struct {
	Server    string // https://host:port
	TokenFile string // bearer token, re-read when it changes (bound tokens rotate)
	CAFile    string
	// QPS and Burst bound the request rate (defaults 20 and 40).
	QPS   float64
	Burst int
}

// InCluster returns the service account configuration of the Pod.
func InCluster() (Config, error) {
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return Config{}, errors.New("not running in a Kubernetes Pod (KUBERNETES_SERVICE_HOST is not set)")
	}
	return Config{Server: "https://" + net.JoinHostPort(host, port), TokenFile: saDir + "/token", CAFile: saDir + "/ca.crt"}, nil
}

// StatusError is an API error response.
type StatusError struct {
	Code    int
	Reason  string
	Message string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("kubernetes API: %d %s: %s", e.Code, e.Reason, e.Message)
}

// IsNotFound, IsAlreadyExists, IsGone and IsForbidden classify API errors.
func IsNotFound(err error) bool { return code(err) == http.StatusNotFound }
func IsAlreadyExists(err error) bool {
	return code(err) == http.StatusConflict && reason(err) == "AlreadyExists"
}
func IsGone(err error) bool      { return code(err) == http.StatusGone }
func IsForbidden(err error) bool { return code(err) == http.StatusForbidden }

func code(err error) int {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code
	}
	return 0
}

func reason(err error) string {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Reason
	}
	return ""
}

// Client is a bounded Kubernetes API client.
type Client struct {
	cfg  Config
	http *http.Client
	lim  *limiter

	tmu      sync.Mutex
	token    string
	tokenAt  time.Time
	requests atomic.Int64
	errors   atomic.Int64
}

// New creates a client.
func New(cfg Config) (*Client, error) {
	if !strings.HasPrefix(cfg.Server, "https://") {
		return nil, errors.New("kubernetes API server must be https")
	}
	pem, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("kubernetes CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("kubernetes CA: no certificate found")
	}
	if cfg.QPS <= 0 {
		cfg.QPS = 20
	}
	if cfg.Burst <= 0 {
		cfg.Burst = 40
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, MaxIdleConnsPerHost: 8,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second, IdleConnTimeout: 90 * time.Second}
	c := &Client{cfg: cfg, http: &http.Client{Transport: tr}, lim: newLimiter(cfg.QPS, cfg.Burst)}
	if _, err := c.bearer(); err != nil {
		return nil, err
	}
	return c, nil
}

// Stats are request counters (metrics).
func (c *Client) Stats() (requests, errors int64) { return c.requests.Load(), c.errors.Load() }

func (c *Client) bearer() (string, error) {
	c.tmu.Lock()
	defer c.tmu.Unlock()
	if c.token != "" && time.Since(c.tokenAt) < time.Minute {
		return c.token, nil
	}
	b, err := os.ReadFile(c.cfg.TokenFile)
	if err != nil {
		if c.token != "" {
			return c.token, nil
		}
		return "", fmt.Errorf("kubernetes token: %w", err)
	}
	c.token, c.tokenAt = strings.TrimSpace(string(b)), time.Now()
	return c.token, nil
}

// do sends one request. Idempotent requests (GET, DELETE) are retried on
// transport errors, 429 and 5xx with backoff, at most 3 times; a create
// (POST) is never retried here: callers create deterministic names and
// treat AlreadyExists as success after checking ownership.
func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var buf []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		buf = b
	}
	retries := 0
	if method == http.MethodGet || method == http.MethodDelete {
		retries = 3
	}
	backoff := 200 * time.Millisecond
	for attempt := 0; ; attempt++ {
		err := c.once(ctx, method, path, buf, out)
		if err == nil {
			return nil
		}
		if attempt >= retries || !retryable(err) || ctx.Err() != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff):
		}
		backoff *= 2
	}
}

func retryable(err error) bool {
	var se *StatusError
	if errors.As(err, &se) {
		return se.Code == http.StatusTooManyRequests || se.Code >= 500
	}
	return true // transport error
}

func (c *Client) once(ctx context.Context, method, path string, body []byte, out any) error {
	resp, err := c.send(ctx, method, path, body, 30*time.Second)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxObject+1))
	if err != nil {
		c.errors.Add(1)
		return err
	}
	if len(b) > maxObject {
		c.errors.Add(1)
		return errors.New("kubernetes API: response too large")
	}
	if resp.StatusCode >= 300 {
		c.errors.Add(1)
		return statusError(resp.StatusCode, b)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func statusError(code int, b []byte) error {
	var st struct {
		Reason  string `json:"reason"`
		Message string `json:"message"`
	}
	json.Unmarshal(b, &st)
	if st.Message == "" {
		st.Message = http.StatusText(code)
	}
	return &StatusError{Code: code, Reason: st.Reason, Message: st.Message}
}

// send performs one HTTP exchange (rate-limited, with a timeout for the
// response headers; the caller bounds the body).
func (c *Client) send(ctx context.Context, method, path string, body []byte, timeout time.Duration) (*http.Response, error) {
	if err := c.lim.wait(ctx); err != nil {
		return nil, err
	}
	tok, err := c.bearer()
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	rctx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		rctx, cancel = context.WithTimeout(ctx, timeout)
	}
	req, err := http.NewRequestWithContext(rctx, method, c.cfg.Server+path, rd)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "aheadloop-kubernetes-executor")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.requests.Add(1)
	resp, err := c.http.Do(req)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		c.errors.Add(1)
		return nil, err
	}
	if cancel != nil {
		resp.Body = &cancelBody{ReadCloser: resp.Body, cancel: cancel}
	}
	return resp, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error { err := b.ReadCloser.Close(); b.cancel(); return err }

// ---------- resources ----------

func jobsPath(ns string) string { return "/apis/batch/v1/namespaces/" + url.PathEscape(ns) + "/jobs" }
func podsPath(ns string) string { return "/api/v1/namespaces/" + url.PathEscape(ns) + "/pods" }
func secretsPath(ns string) string {
	return "/api/v1/namespaces/" + url.PathEscape(ns) + "/secrets"
}

// Version returns the API server's gitVersion.
func (c *Client) Version(ctx context.Context) (string, error) {
	var v struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := c.do(ctx, http.MethodGet, "/version", nil, &v); err != nil {
		return "", err
	}
	return v.GitVersion, nil
}

// CreateJob creates a Job.
func (c *Client) CreateJob(ctx context.Context, j *Job) (*Job, error) {
	j.APIVersion, j.Kind = "batch/v1", "Job"
	var out Job
	if err := c.do(ctx, http.MethodPost, jobsPath(j.Metadata.Namespace), j, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetJob reads a Job.
func (c *Client) GetJob(ctx context.Context, ns, name string) (*Job, error) {
	var out Job
	if err := c.do(ctx, http.MethodGet, jobsPath(ns)+"/"+url.PathEscape(name), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteJob deletes a Job and (in the background) its Pods. Not found is
// success.
func (c *Client) DeleteJob(ctx context.Context, ns, name string) error {
	body := map[string]any{"apiVersion": "v1", "kind": "DeleteOptions", "propagationPolicy": "Background", "gracePeriodSeconds": 5}
	err := c.do(ctx, http.MethodDelete, jobsPath(ns)+"/"+url.PathEscape(name), body, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// ListJobs lists Jobs matching a label selector.
func (c *Client) ListJobs(ctx context.Context, ns, selector string) ([]Job, string, error) {
	var out struct {
		Metadata struct {
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
		Items []Job `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, jobsPath(ns)+"?labelSelector="+url.QueryEscape(selector)+"&limit=500", nil, &out); err != nil {
		return nil, "", err
	}
	return out.Items, out.Metadata.ResourceVersion, nil
}

// ListPods lists Pods matching a label selector.
func (c *Client) ListPods(ctx context.Context, ns, selector string) ([]Pod, string, error) {
	var out struct {
		Metadata struct {
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
		Items []Pod `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, podsPath(ns)+"?labelSelector="+url.QueryEscape(selector)+"&limit=500", nil, &out); err != nil {
		return nil, "", err
	}
	return out.Items, out.Metadata.ResourceVersion, nil
}

// CreateSecret creates a Secret (the executor never reads Secrets).
func (c *Client) CreateSecret(ctx context.Context, s *Secret) error {
	s.APIVersion, s.Kind = "v1", "Secret"
	return c.do(ctx, http.MethodPost, secretsPath(s.Metadata.Namespace), s, nil)
}

// DeleteSecret deletes a Secret; not found is success.
func (c *Client) DeleteSecret(ctx context.Context, ns, name string) error {
	err := c.do(ctx, http.MethodDelete, secretsPath(ns)+"/"+url.PathEscape(name), nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// PodLog streams a container's log (follow: until the container ends),
// at most limit bytes.
func (c *Client) PodLog(ctx context.Context, ns, pod, container string, follow bool, limit int64) (io.ReadCloser, error) {
	q := url.Values{"container": {container}}
	if follow {
		q.Set("follow", "true")
	}
	if limit > 0 {
		q.Set("limitBytes", fmt.Sprint(limit))
	}
	resp, err := c.send(ctx, http.MethodGet, podsPath(ns)+"/"+url.PathEscape(pod)+"/log?"+q.Encode(), nil, 0)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		c.errors.Add(1)
		return nil, statusError(resp.StatusCode, b)
	}
	if limit > 0 {
		return struct {
			io.Reader
			io.Closer
		}{io.LimitReader(resp.Body, limit), resp.Body}, nil
	}
	return resp.Body, nil
}

// ---------- watch ----------

// WatchEvent is one watch event.
type WatchEvent[T any] struct {
	Type   string // ADDED, MODIFIED, DELETED, BOOKMARK, ERROR
	Object T
}

// watch streams events of a collection from rv until the server ends the
// watch (timeoutSeconds), ctx ends, or an error occurs. A 410 Gone (rv too
// old) is returned as IsGone: the caller lists again.
func watch[T any](ctx context.Context, c *Client, path, selector, rv string, fn func(WatchEvent[T])) (string, error) {
	q := url.Values{"watch": {"1"}, "labelSelector": {selector}, "resourceVersion": {rv}, "allowWatchBookmarks": {"true"}, "timeoutSeconds": {"240"}}
	resp, err := c.send(ctx, http.MethodGet, path+"?"+q.Encode(), nil, 0)
	if err != nil {
		return rv, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		c.errors.Add(1)
		return rv, statusError(resp.StatusCode, b)
	}
	dec := json.NewDecoder(bufio.NewReaderSize(io.LimitReader(resp.Body, 1<<30), 64<<10))
	for {
		var raw struct {
			Type   string          `json:"type"`
			Object json.RawMessage `json:"object"`
		}
		if err := dec.Decode(&raw); err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return rv, nil
			}
			return rv, err
		}
		if len(raw.Object) > maxObject {
			return rv, errors.New("kubernetes API: watch object too large")
		}
		if raw.Type == "ERROR" {
			var st struct {
				Code    int    `json:"code"`
				Reason  string `json:"reason"`
				Message string `json:"message"`
			}
			json.Unmarshal(raw.Object, &st)
			return rv, &StatusError{Code: st.Code, Reason: st.Reason, Message: st.Message}
		}
		var meta struct {
			Metadata ObjectMeta `json:"metadata"`
		}
		if err := json.Unmarshal(raw.Object, &meta); err != nil {
			return rv, err
		}
		if meta.Metadata.ResourceVersion != "" {
			rv = meta.Metadata.ResourceVersion
		}
		if raw.Type == "BOOKMARK" {
			continue
		}
		var obj T
		if err := json.Unmarshal(raw.Object, &obj); err != nil {
			return rv, err
		}
		fn(WatchEvent[T]{Type: raw.Type, Object: obj})
	}
}

// WatchPods watches Pods matching a selector from rv.
func (c *Client) WatchPods(ctx context.Context, ns, selector, rv string, fn func(WatchEvent[Pod])) (string, error) {
	return watch(ctx, c, podsPath(ns), selector, rv, fn)
}

// WatchJobs watches Jobs matching a selector from rv.
func (c *Client) WatchJobs(ctx context.Context, ns, selector, rv string, fn func(WatchEvent[Job])) (string, error) {
	return watch(ctx, c, jobsPath(ns), selector, rv, fn)
}

// ---------- rate limiting ----------

type limiter struct {
	mu     sync.Mutex
	rate   float64
	burst  float64
	tokens float64
	last   time.Time
}

func newLimiter(qps float64, burst int) *limiter {
	return &limiter{rate: qps, burst: float64(burst), tokens: float64(burst), last: time.Now()}
}

func (l *limiter) wait(ctx context.Context) error {
	for {
		l.mu.Lock()
		now := time.Now()
		l.tokens = min(l.burst, l.tokens+now.Sub(l.last).Seconds()*l.rate)
		l.last = now
		if l.tokens >= 1 {
			l.tokens--
			l.mu.Unlock()
			return nil
		}
		need := time.Duration((1 - l.tokens) / l.rate * float64(time.Second))
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(need):
		}
	}
}
