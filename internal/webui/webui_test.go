package webui

// Tests of the browser adapter against a real daemon and engine (a fake
// executor stands in for Docker; the real Docker path is covered by
// test/e2e). Security regression tests first, then contract and live
// update tests.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/daemon"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/evidence"
	"github.com/mihnk/aheadloop/internal/executor"
)

// fakeExec passes a check unless main.txt contains "bad"; it prints a
// secret and terminal escapes to exercise output sanitising.
type fakeExec struct{}

func (fakeExec) Name() string { return "fake" }
func (fakeExec) Resolve(_ context.Context, ref string) (evidence.Environment, error) {
	s := sha256.Sum256([]byte(ref))
	return evidence.Environment{Executor: "fake", ImageRef: ref, ImageID: "sha256:" + hex.EncodeToString(s[:])}, nil
}
func (fakeExec) Cleanup(context.Context) (int, error) { return 0, nil }
func (fakeExec) BuildEnvironment(context.Context) (evidence.Environment, error) {
	return evidence.Environment{Executor: "fake"}, nil
}
func (fakeExec) Build(context.Context, executor.BuildSpec) executor.BuildResult {
	return executor.BuildResult{Result: executor.Result{Outcome: evidence.Errored, Reason: "no builds in these tests"}}
}
func (fakeExec) Run(ctx context.Context, s executor.Spec) executor.Result {
	res := executor.Result{StartedAt: time.Now().UTC()}
	b, _ := os.ReadFile(filepath.Join(s.Workspace, "main.txt"))
	out := "\x1b[31mrunning " + s.Check.Name + "\x1b[0m\npassword=hunter2-very-secret\n<script>alert(1)</script>\n"
	select {
	case <-time.After(80 * time.Millisecond):
	case <-ctx.Done():
		res.Outcome, res.FinishedAt = evidence.Cancelled, time.Now().UTC()
		return res
	}
	res.Outcome = evidence.Passed
	if strings.Contains(string(b), "bad") {
		res.Outcome, res.ExitCode, res.Reason = evidence.Failed, 1, "exit code 1"
		out += "main.txt:1: bad content\n"
	}
	os.WriteFile(s.LogPath, []byte(out), 0o600)
	res.Tail, res.FinishedAt = out, time.Now().UTC()
	return res
}

const cfg = `{"version": 1, "project": {"id": "ui-test"}, "defaults": {"image": "img:1", "timeout_seconds": 5},
 "checks": [{"name": "build", "run": ["x"]}, {"name": "test", "run": ["x"], "depends_on": ["build"]},
            {"name": "lint", "run": ["x"], "required": false}]}`

type env struct {
	t      *testing.T
	home   string
	d      *daemon.Daemon
	up     *api.Client
	s      *Server
	base   string
	port   int
	logBuf *syncBuf
	cancel func()
	now    time.Time
	mu     sync.Mutex
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func (e *env) clock() time.Time { e.mu.Lock(); defer e.mu.Unlock(); return e.now }
func (e *env) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func (e *env) startDaemon() {
	e.t.Helper()
	d, err := daemon.Start(daemon.Options{Paths: daemon.Paths{Home: e.home}, Version: "test", MaxParallel: 2, Executor: fakeExec{},
		Debounce: 100 * time.Millisecond})
	if err != nil {
		e.t.Fatal(err)
	}
	e.d = d
}

func newEnv(t *testing.T) *env {
	t.Helper()
	// Unix socket paths are short-limited: keep the home short.
	home, err := os.MkdirTemp("", "alui")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	e := &env{t: t, home: home, now: time.Now(), logBuf: &syncBuf{}}
	e.startDaemon()
	e.up = api.NewClient(daemon.Paths{Home: home}.Socket())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.port = ln.Addr().(*net.TCPAddr).Port
	e.base = "http://127.0.0.1:" + strconv.Itoa(e.port)
	assets := fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>Aheadloop</title>")}, "assets/app.js": {Data: []byte("console.log(1)")}}
	e.s = New(Options{Port: e.port, Upstream: e.up, Version: "test", Assets: assets, Logger: log.New(e.logBuf, "", 0), Now: e.clock,
		Poll: 50 * time.Millisecond, Docker: func(context.Context) (string, error) { return "test-docker", nil },
		Integrations: func(context.Context, []string) any { return map[string]any{"providers": []any{}} }})
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel = cancel
	e.s.Start(ctx)
	go e.s.Serve(ctx, ln)
	t.Cleanup(func() {
		cancel()
		if e.d != nil {
			e.d.Stop()
		}
	})
	return e
}

// do sends a browser-like request.
func (e *env) do(method, path string, body io.Reader, hdr map[string]string) *http.Response {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.base+path, body)
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	return resp
}

func (e *env) login() string {
	e.t.Helper()
	code := e.s.NewCode()
	resp := e.do("POST", authPath, strings.NewReader(`{"code":"`+code+`"}`), map[string]string{"Origin": e.base, "Content-Type": "application/json", "Sec-Fetch-Site": "same-origin"})
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		e.t.Fatalf("login: %d %s", resp.StatusCode, b)
	}
	if len(resp.Cookies()) != 0 || resp.Header.Get("Set-Cookie") != "" {
		e.t.Fatal("sign-in set a cookie")
	}
	var out struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(b, &out) != nil || out.Token == "" {
		e.t.Fatalf("no token: %s", b)
	}
	return out.Token
}

func authz(tok string) string { return "Bearer " + tok }

func (e *env) get(path, tok string, out any) int {
	e.t.Helper()
	resp := e.do("GET", path, nil, map[string]string{"Authorization": authz(tok), "Sec-Fetch-Site": "same-origin"})
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode == 200 {
		var env struct {
			API  string          `json:"api"`
			Data json.RawMessage `json:"data"`
			Meta json.RawMessage `json:"meta"`
		}
		if err := json.Unmarshal(b, &env); err != nil || env.API != "aheadloop.ui/v1" {
			e.t.Fatalf("%s: not an aheadloop.ui/v1 envelope: %s", path, b)
		}
		if err := json.Unmarshal(env.Data, out); err != nil {
			e.t.Fatalf("%s: %v: %s", path, err, b)
		}
	}
	return resp.StatusCode
}

func (e *env) workspace(content string) string {
	ws := e.t.TempDir()
	os.WriteFile(filepath.Join(ws, "aheadloop.json"), []byte(cfg), 0o644)
	os.WriteFile(filepath.Join(ws, "main.txt"), []byte(content), 0o644)
	var res engine.ApproveResult
	if err := e.up.Do(context.Background(), "POST", "/v1/policy/approve", engine.ApproveInput{Workspace: ws, Source: "test", OnlyIfUnset: true}, &res); err != nil {
		e.t.Fatal(err)
	}
	return ws
}

func (e *env) session(ws string) *engine.Session {
	var s engine.Session
	if err := e.up.Do(context.Background(), "POST", "/v1/sessions", engine.StartSessionInput{Workspace: ws, Agent: "tester"}, &s); err != nil {
		e.t.Fatal(err)
	}
	return &s
}

func (e *env) verify(s *engine.Session) *engine.Request {
	var r engine.Request
	if err := e.up.Do(context.Background(), "POST", "/v1/requests", engine.SubmitInput{Session: s.ID}, &r); err != nil {
		e.t.Fatal(err)
	}
	// Wait releases on the first failure; poll until the request completes.
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var q engine.Request
		if err := e.up.Do(context.Background(), "GET", "/v1/requests/"+r.ID, nil, &q); err != nil {
			e.t.Fatal(err)
		}
		if q.State != engine.RequestActive {
			return &q
		}
		time.Sleep(20 * time.Millisecond)
	}
	e.t.Fatal("request did not complete")
	return nil
}

// ---------- security ----------

func TestRejectsForeignHostsOriginsAndSites(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	ck := authz(tok)
	cases := []struct {
		name string
		hdr  map[string]string
		want int
	}{
		{"DNS rebinding (foreign Host)", map[string]string{"Host": "attacker.example:" + strconv.Itoa(e.port), "Authorization": ck}, 421},
		{"foreign Host without port", map[string]string{"Host": "127.0.0.1", "Authorization": ck}, 421},
		{"cross-site fetch", map[string]string{"Sec-Fetch-Site": "cross-site", "Authorization": ck}, 403},
		{"same-site, other port", map[string]string{"Sec-Fetch-Site": "same-site", "Authorization": ck}, 403},
		{"foreign Origin", map[string]string{"Origin": "http://attacker.example", "Authorization": ck}, 403},
		{"other local origin", map[string]string{"Origin": "http://127.0.0.1:1", "Authorization": ck}, 403},
		{"null origin", map[string]string{"Origin": "null", "Authorization": ck}, 403},
		{"no token", map[string]string{"Sec-Fetch-Site": "same-origin"}, 401},
		{"forged token", map[string]string{"Authorization": "Bearer forged"}, 401},
		{"token as a cookie (legacy style)", map[string]string{"Cookie": "aheadloop_ui_" + strconv.Itoa(e.port) + "=" + tok}, 401},
		{"token in the query string", map[string]string{}, 400},
		{"token issued for another host alias", map[string]string{"Host": "localhost:" + strconv.Itoa(e.port), "Authorization": ck}, 401},
		{"basic auth scheme", map[string]string{"Authorization": "Basic " + tok}, 401},
		{"same origin", map[string]string{"Origin": e.base, "Sec-Fetch-Site": "same-origin", "Authorization": ck}, 200},
	}
	for _, c := range cases {
		path := "/api/v1/sessions"
		if strings.Contains(c.name, "query string") {
			path += "?token=" + tok
		}
		resp := e.do("GET", path, nil, c.hdr)
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("%s: got %d, want %d", c.name, resp.StatusCode, c.want)
		}
	}
	// Even the static UI refuses foreign hosts (rebinding cannot load it).
	if resp := e.do("GET", "/", nil, map[string]string{"Host": "attacker.example"}); resp.StatusCode != 421 {
		t.Fatalf("static via foreign host: %d", resp.StatusCode)
	}
}

func TestBrowserAPIIsReadOnlyAndAllowlisted(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	ck := map[string]string{"Authorization": authz(tok), "Origin": e.base, "Content-Type": "application/json"}
	for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		for _, p := range []string{"/api/v1/sessions", "/api/v1/policy/approve", "/api/v1/requests", "/api/v1/shutdown"} {
			resp := e.do(m, p, strings.NewReader(`{}`), ck)
			resp.Body.Close()
			if resp.StatusCode != 405 {
				t.Errorf("%s %s: %d (must be rejected)", m, p, resp.StatusCode)
			}
		}
	}
	// Daemon endpoints are not reachable through the adapter by any path.
	for _, p := range []string{"/api/v1/shutdown", "/api/v1/policy", "/api/v1/policy/approve", "/api/v1/integrations/attach", "/api/v1/status",
		"/api/v1/requests/req_0123456789abcdef01234567/cancel", "/v1/status", "/api/v1/../../v1/status", "/api/v2/sessions"} {
		code := e.get(p, tok, nil)
		if p == "/v1/status" || p == "/api/v1/../../v1/status" {
			// Not an API path: answered by the static UI (index.html), never the daemon.
			if code != 200 {
				t.Errorf("%s: %d", p, code)
			}
			continue
		}
		if code != 404 {
			t.Errorf("GET %s: %d (must be 404)", p, code)
		}
	}
	// Path and query validation happens before the daemon is asked.
	for _, p := range []string{"/api/v1/sessions/..%2f..%2fetc", "/api/v1/sessions/ses_XYZ", "/api/v1/requests/req_0123456789abcdef/log?check=..%2f..%2fx",
		"/api/v1/sessions?limit=100000", "/api/v1/events?limit=0", "/api/v1/projects/a%2Fb", "/api/v1/events?after=-1"} {
		if code := e.get(p, tok, nil); code != 400 && code != 404 {
			t.Errorf("GET %s: %d (must be rejected)", p, code)
		}
	}
}

func TestSignInIsOneTimeBoundedAndNeverLogged(t *testing.T) {
	e := newEnv(t)
	post := func(body string, hdr map[string]string) int {
		resp := e.do("POST", authPath, strings.NewReader(body), hdr)
		resp.Body.Close()
		return resp.StatusCode
	}
	ok := map[string]string{"Origin": e.base, "Content-Type": "application/json"}
	code := e.s.NewCode()
	if c := post(`{"code":"`+code+`"}`, map[string]string{"Content-Type": "application/json"}); c != 403 {
		t.Fatalf("no Origin: %d", c)
	}
	if c := post(`{"code":"`+code+`"}`, map[string]string{"Origin": e.base, "Content-Type": "text/plain"}); c != 403 {
		t.Fatalf("form-style content type: %d", c)
	}
	if c := post(`{"code":"`+code+`"}`, map[string]string{"Origin": "http://attacker.example", "Content-Type": "application/json"}); c != 403 {
		t.Fatalf("foreign origin: %d", c)
	}
	resp := e.do("POST", authPath, strings.NewReader(`{"code":"`+code+`"}`), ok)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("valid code: %d", resp.StatusCode)
	}
	// no cookie (cookies are not port-isolated); the token is in the
	// same-origin response body only, never cached.
	if resp.Header.Get("Set-Cookie") != "" || resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("sign-in response headers: %v", resp.Header)
	}
	var signed struct {
		Token string `json:"token"`
	}
	json.Unmarshal(body, &signed)
	tok := signed.Token
	if c := post(`{"code":"`+code+`"}`, ok); c != 401 {
		t.Fatalf("reused code: %d", c)
	}
	expiring := e.s.NewCode()
	e.advance(codeTTL + time.Second)
	if c := post(`{"code":"`+expiring+`"}`, ok); c != 401 {
		t.Fatalf("expired code: %d", c)
	}
	if c := post(`{"code":"x","extra":1}`, ok); c != 400 {
		t.Fatalf("unknown field: %d", c)
	}
	if c := post(`{"code":"`+strings.Repeat("a", 5000)+`"}`, ok); c != 400 {
		t.Fatalf("oversized body: %d", c)
	}
	for i := 0; i < maxAuthFailure+1; i++ {
		post(`{"code":"guess-`+strconv.Itoa(i)+`"}`, ok)
	}
	if c := post(`{"code":"`+e.s.NewCode()+`"}`, ok); c != 429 {
		t.Fatalf("not throttled: %d", c)
	}
	// Sessions expire.
	e.advance(sessionTTL)
	if c := e.get("/api/v1/system", tok, nil); c != 401 {
		t.Fatalf("expired session accepted: %d", c)
	}
	if l := e.logBuf.String(); strings.Contains(l, code) || strings.Contains(l, tok) {
		t.Fatal("a credential reached the log")
	}
}

func TestSecurityHeadersAndStaticWithoutAuth(t *testing.T) {
	e := newEnv(t)
	resp := e.do("GET", "/sessions/ses_abc", nil, nil) // client route -> index.html
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "<title>Aheadloop") {
		t.Fatalf("index: %d %s", resp.StatusCode, b)
	}
	h := resp.Header
	if !strings.Contains(h.Get("Content-Security-Policy"), "script-src 'self'") || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" || h.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("headers: %v", h)
	}
	if h.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("CORS must never be enabled")
	}
	resp = e.do("GET", "/api/v1/system", nil, nil)
	resp.Body.Close()
	if resp.Header.Get("Cache-Control") != "no-store" || resp.StatusCode != 401 {
		t.Fatalf("api without auth: %d %v", resp.StatusCode, resp.Header)
	}
}

// ---------- contracts against real engine data ----------

func TestContractsWithRealEngineData(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	// Empty system: analytics are unknown, not zero.
	var an engine.Analytics
	if e.get("/api/v1/analytics", tok, &an) != 200 || an.QueueLatency.Count != 0 || an.QueueLatency.P50 != nil || an.FirstFeedback.P50 != nil || len(an.Unavailable) == 0 {
		t.Fatalf("empty analytics: %+v", an)
	}
	var sys systemView
	if e.get("/api/v1/system", tok, &sys) != 200 || sys.Daemon.State != "running" || sys.Docker.Version != "test-docker" || sys.UI.Mode != "live" {
		t.Fatalf("system: %+v", sys)
	}
	ws := e.workspace("bad")
	s := e.session(ws)
	r := e.verify(s)
	if r.Result != engine.ResultFailed {
		t.Fatalf("expected a failed request: %+v", r)
	}
	var items []sessionItem
	if e.get("/api/v1/sessions?limit=10", tok, &items) != 200 || len(items) != 1 || items[0].LastRequest == nil || items[0].LastRequest.ID != r.ID {
		t.Fatalf("sessions: %+v", items)
	}
	if items[0].LastRequest.Checks[0].Tail != "" {
		t.Fatal("list views must not carry check output")
	}
	var d sessionDetail
	if e.get("/api/v1/sessions/"+s.ID, tok, &d) != 200 || d.GateNow == nil || d.GateNow.State != "failed" || len(d.Requests) != 1 || len(d.Events) == 0 {
		t.Fatalf("session detail: %+v", d)
	}
	// Looking at the gate is quiet: no gate events, no new requests.
	var before, after []map[string]any
	e.get("/api/v1/events?type=gate&limit=500", tok, &before)
	for i := 0; i < 3; i++ {
		e.s.cache = newCache(e.clock) // defeat the 2 s cache
		e.get("/api/v1/sessions/"+s.ID, tok, &d)
	}
	e.get("/api/v1/events?type=gate&limit=500", tok, &after)
	if len(after) != len(before) || len(d.Requests) != 1 {
		t.Fatalf("viewing a session produced activity: %d -> %d gate events, %d requests", len(before), len(after), len(d.Requests))
	}
	var rd requestDetail
	if e.get("/api/v1/requests/"+r.ID, tok, &rd) != 200 || rd.Gate == nil || rd.Gate.Mode != "request" || rd.Gate.State != "failed" {
		t.Fatalf("request detail: %+v", rd)
	}
	for _, c := range rd.Request.Checks {
		if strings.Contains(c.Tail, "hunter2") || strings.Contains(c.Tail, "\x1b") {
			t.Fatalf("unsanitised tail: %q", c.Tail)
		}
	}
	var lv logView
	if e.get("/api/v1/requests/"+r.ID+"/log?check=build", tok, &lv) != 200 || strings.Contains(lv.Text, "hunter2") || strings.Contains(lv.Text, "\x1b") ||
		lv.Redactions == 0 || !strings.Contains(lv.Text, "<script>") {
		// The markup stays as text (the UI renders text, never HTML).
		t.Fatalf("log: %+v", lv)
	}
	var page []map[string]any
	if e.get("/api/v1/requests?session="+s.ID+"&limit=1&offset=0", tok, &page) != 200 || len(page) != 1 {
		t.Fatalf("requests page: %v", page)
	}
	var evs []map[string]any
	if e.get("/api/v1/events?after=0&limit=2", tok, &evs) != 200 || len(evs) != 2 {
		t.Fatalf("events after: %v", evs)
	}
	var proj projectView
	if e.get("/api/v1/projects/ui-test", tok, &proj) != 200 || proj.Project.Approved == "" || len(proj.Project.Checks) != 3 || proj.Pending == nil || !proj.Pending.Matches {
		t.Fatalf("project: %+v", proj)
	}
	var sched engine.SchedulerView
	if e.get("/api/v1/scheduler", tok, &sched) != 200 || sched.MaxParallel != 2 || len(sched.Decisions) == 0 || sched.Decisions[0].Basis == "" {
		t.Fatalf("scheduler: %+v", sched)
	}
	if e.get("/api/v1/analytics", tok, &an) != 200 || an.Requests.Total != 1 || an.Checks.Failed == 0 || an.ExecutionTime.Count == 0 || an.FirstFeedback.Count != 1 {
		t.Fatalf("analytics: %+v", an)
	}
	var ig integrationsView
	if e.get("/api/v1/integrations", tok, &ig) != 200 || ig.Runtime["claude-code"].Sessions != 0 {
		t.Fatalf("integrations: %+v", ig)
	}
	// The daemon goes away: explicit unavailable states, never stale success.
	e.d.Stop()
	e.d = nil
	var down systemView
	if e.get("/api/v1/system", tok, &down) != 200 || down.Daemon.State != "not_running" || down.Daemon.Status != nil {
		t.Fatalf("system without daemon: %+v", down)
	}
	resp := e.do("GET", "/api/v1/sessions", nil, map[string]string{"Authorization": authz(tok)})
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 503 || !strings.Contains(string(b), "daemon_unavailable") {
		t.Fatalf("sessions without daemon: %d %s", resp.StatusCode, b)
	}
	// Restart: history is still there.
	e.startDaemon()
	if e.get("/api/v1/sessions", tok, &items) != 200 || len(items) != 1 {
		t.Fatalf("after restart: %+v", items)
	}
}

// ---------- live updates ----------

type sse struct {
	id    int64
	event string
	data  string
}

func (e *env) stream(tok string, last int64) (<-chan sse, func()) {
	e.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", e.base+"/api/v1/stream", nil)
	req.Header.Set("Authorization", authz(tok))
	if last > 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatInt(last, 10))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		e.t.Fatalf("stream: %v %v", err, resp)
	}
	ch := make(chan sse, 1024)
	go func() {
		defer close(ch)
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		var m sse
		for sc.Scan() {
			l := sc.Text()
			switch {
			case l == "":
				if m.event != "" {
					ch <- m
				}
				m = sse{}
			case strings.HasPrefix(l, "id: "):
				m.id, _ = strconv.ParseInt(l[4:], 10, 64)
			case strings.HasPrefix(l, "event: "):
				m.event = l[7:]
			case strings.HasPrefix(l, "data: "):
				m.data = l[6:]
			}
		}
	}()
	return ch, cancel
}

func collect(ch <-chan sse, until func(sse) bool, d time.Duration) []sse {
	var out []sse
	t := time.After(d)
	for {
		select {
		case m, ok := <-ch:
			if !ok {
				return out
			}
			out = append(out, m)
			if until(m) {
				return out
			}
		case <-t:
			return out
		}
	}
}

func TestLiveUpdatesResumeAndDaemonRestart(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	time.Sleep(150 * time.Millisecond) // the hub primes its cursor
	ch, stop := e.stream(tok, 0)
	if m := collect(ch, func(sse) bool { return true }, 2*time.Second); len(m) == 0 || m[0].event != "hello" {
		t.Fatalf("hello: %+v", m)
	}
	s := e.session(e.workspace("ok"))
	r := e.verify(s)
	got := collect(ch, func(m sse) bool {
		return strings.Contains(m.data, `"verification.completed"`) && strings.Contains(m.data, `"`+r.ID+`"`)
	}, 5*time.Second)
	var ids []int64
	for _, m := range got {
		if m.event == "aheadloop" {
			ids = append(ids, m.id)
		}
	}
	if len(ids) < 3 {
		t.Fatalf("live events: %+v", got)
	}
	for i := 1; i < len(ids); i++ {
		if ids[i] <= ids[i-1] {
			t.Fatalf("ids not increasing (duplicate or out of order): %v", ids)
		}
	}
	stop()
	// Reconnect with Last-Event-ID: exactly the missed events, no duplicates.
	mid := ids[len(ids)/2]
	ch2, stop2 := e.stream(tok, mid)
	re := collect(ch2, func(m sse) bool { return m.id == ids[len(ids)-1] }, 3*time.Second)
	var seen []int64
	for _, m := range re {
		if m.event == "aheadloop" {
			seen = append(seen, m.id)
		}
	}
	if len(seen) == 0 || seen[0] <= mid || seen[len(seen)-1] != ids[len(ids)-1] {
		t.Fatalf("resume after %d: %v (had %v)", mid, seen, ids)
	}
	// Resuming from before the ring: an explicit reset, not silent loss.
	ch3, stop3 := e.stream(tok, 1)
	if m := collect(ch3, func(m sse) bool { return m.event == "reset" || m.event == "aheadloop" }, 2*time.Second); len(m) < 2 || m[len(m)-1].event == "" {
		t.Fatalf("old cursor: %+v", m)
	}
	stop3()
	// Daemon restart: down, then up with a reset (state may have changed).
	e.d.Stop()
	e.d = nil
	down := collect(ch2, func(m sse) bool { return m.event == "daemon" && strings.Contains(m.data, `"down"`) }, 3*time.Second)
	if len(down) == 0 || down[len(down)-1].event != "daemon" {
		t.Fatalf("no daemon-down notice: %+v", down)
	}
	e.startDaemon()
	up := collect(ch2, func(m sse) bool { return m.event == "reset" }, 3*time.Second)
	if len(up) == 0 || up[len(up)-1].event != "reset" {
		t.Fatalf("no reset after restart: %+v", up)
	}
	stop2()
}

func TestStreamConnectionsAreBounded(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	var stops []func()
	for i := 0; i < maxClients; i++ {
		_, stop := e.stream(tok, 0)
		stops = append(stops, stop)
	}
	time.Sleep(50 * time.Millisecond)
	resp := e.do("GET", "/api/v1/stream", nil, map[string]string{"Authorization": authz(tok)})
	resp.Body.Close()
	if resp.StatusCode != 503 {
		t.Fatalf("stream %d accepted: %d", maxClients+1, resp.StatusCode)
	}
	for _, s := range stops {
		s()
	}
}

// A slow client is disconnected instead of growing memory.
func TestSlowStreamClientIsDropped(t *testing.T) {
	h := newHub(nil, time.Second, log.New(io.Discard, "", 0))
	c, _, err := h.subscribe(0, false)
	if err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	for i := 0; i < clientBuffer+10; i++ {
		h.broadcast(message{id: int64(i + 1), event: "aheadloop", data: []byte(fmt.Sprint(i))})
	}
	n := len(h.clients)
	h.mu.Unlock()
	if n != 0 {
		t.Fatal("slow client kept")
	}
	drained := 0
	for range c {
		drained++
	}
	if drained != clientBuffer {
		t.Fatalf("buffered %d", drained)
	}
}

func TestDevOriginValidation(t *testing.T) {
	for s, want := range map[string]bool{"http://localhost:5173": true, "http://127.0.0.1:5173": true, "https://localhost:5173": false,
		"http://localhost": false, "http://evil.example:5173": false, "http://localhost:5173/x": false, "http://user@localhost:1": false} {
		if ValidDevOrigin(s) != want {
			t.Errorf("%s: want %v", s, want)
		}
	}
}

// the browser credential is never something the browser
// would attach to another port of the same host. A cookie would be (cookies
// ignore ports); the bearer token is held by the page and sent explicitly.
func TestCredentialIsNotAPortSharedCookie(t *testing.T) {
	e := newEnv(t)
	// A browser cookie jar shared by every port of 127.0.0.1.
	jar := &recordingJar{}
	client := &http.Client{Jar: jar}
	code := e.s.NewCode()
	req, _ := http.NewRequest("POST", e.base+authPath, strings.NewReader(`{"code":"`+code+`"}`))
	req.Header.Set("Origin", e.base)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || jar.set != 0 {
		t.Fatalf("sign-in stored %d cookies (status %d)", jar.set, resp.StatusCode)
	}
	// Another local service (another port) receives nothing credential-like
	// from a browser that signed in: there is nothing for the jar to send.
	other := httptest(t, func(r *http.Request) {
		if len(r.Cookies()) != 0 || r.Header.Get("Authorization") != "" {
			t.Errorf("another port received a credential: %v", r.Header)
		}
	})
	if r, err := client.Get(other); err == nil {
		r.Body.Close()
	}
	var out struct {
		Token string `json:"token"`
	}
	json.Unmarshal(b, &out)
	// Sign-out revokes the token.
	so := e.do("POST", signOutPath, strings.NewReader(`{}`), map[string]string{"Authorization": authz(out.Token), "Origin": e.base, "Content-Type": "application/json"})
	so.Body.Close()
	if so.StatusCode != 204 || e.get("/api/v1/system", out.Token, nil) != 401 {
		t.Fatalf("sign-out: %d", so.StatusCode)
	}
	if l := e.logBuf.String(); strings.Contains(l, out.Token) || strings.Contains(l, code) {
		t.Fatal("a credential reached the log")
	}
}

type recordingJar struct {
	mu  sync.Mutex
	set int
}

func (j *recordingJar) SetCookies(_ *url.URL, cs []*http.Cookie) {
	j.mu.Lock()
	j.set += len(cs)
	j.mu.Unlock()
}
func (j *recordingJar) Cookies(*url.URL) []*http.Cookie { return nil }

// httptest serves f on another loopback port and returns its URL.
func httptest(t *testing.T, f func(*http.Request)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f(r) })}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String() + "/"
}

type countingUp struct {
	inner Upstream
	mu    sync.Mutex
	calls []string
}

func (c *countingUp) Do(ctx context.Context, method, path string, in, out any) error {
	c.mu.Lock()
	c.calls = append(c.calls, method+" "+path)
	c.mu.Unlock()
	return c.inner.Do(ctx, method, path, in, out)
}

func (c *countingUp) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.calls
	c.calls = nil
	return out
}

// the session list costs one daemon call however many
// sessions exist (no per-session request fetch), and the session detail's
// gate comes from a stat-validated observation labelled as such.
func TestSessionListIsOneCallAndDetailGateIsObserved(t *testing.T) {
	e := newEnv(t)
	tok := e.login()
	var last *engine.Session
	for i := 0; i < 5; i++ {
		last = e.session(e.workspace("ok"))
		e.verify(last)
	}
	cu := &countingUp{inner: e.up}
	e.s.o.Upstream = cu
	var items []sessionItem
	if e.get("/api/v1/sessions", tok, &items) != 200 || len(items) != 5 {
		t.Fatalf("sessions: %d", len(items))
	}
	for _, it := range items {
		if it.LastRequest == nil {
			t.Fatalf("item without its latest request: %+v", it.Session.ID)
		}
	}
	if calls := cu.take(); len(calls) != 1 || !strings.HasPrefix(calls[0], "GET /v1/session-items") {
		t.Fatalf("session list made %d daemon calls: %v", len(calls), calls)
	}
	var d sessionDetail
	if e.get("/api/v1/sessions/"+last.ID, tok, &d) != 200 || d.GateNow == nil {
		t.Fatalf("detail: %+v", d)
	}
	if d.GateNow.Mode != "observed" || d.GateNow.Observation == nil || d.GateNow.State != "passed" {
		t.Fatalf("detail gate is not a labelled observation: %+v", d.GateNow)
	}
	for _, c := range cu.take() {
		if strings.Contains(c, "/v1/gate") {
			continue
		}
		if strings.HasPrefix(c, "GET /v1/requests/") {
			t.Fatalf("per-request fetch in the detail: %s", c)
		}
	}
	var cv cacheView
	if e.get("/api/v1/cache", tok, &cv) != 200 || cv.Storage == nil || cv.Storage.Objects.Objects == 0 {
		t.Fatalf("cache view: %+v", cv)
	}
	for _, m := range []string{"POST", "DELETE"} {
		resp := e.do(m, "/api/v1/cache", strings.NewReader(`{}`), map[string]string{"Authorization": authz(tok), "Origin": e.base, "Content-Type": "application/json"})
		resp.Body.Close()
		if resp.StatusCode != 405 {
			t.Fatalf("%s /api/v1/cache: %d (pruning is not a browser action)", m, resp.StatusCode)
		}
	}
}

// A computation cancelled with the browser request that started it is
// never served from the TTL cache to later requests.
func TestCancelledComputationIsNotCached(t *testing.T) {
	c := newCache(time.Now)
	calls := 0
	f := func() (string, error) {
		calls++
		if calls == 1 {
			return "", context.Canceled
		}
		return "ok", nil
	}
	if _, err := cached(c, "k", time.Minute, f); err == nil {
		t.Fatal("first call should fail")
	}
	if v, err := cached(c, "k", time.Minute, f); err != nil || v != "ok" || calls != 2 {
		t.Fatalf("cancellation was cached: %q %v (calls %d)", v, err, calls)
	}
}

// A browser that stops reading a live stream (a real TCP connection whose
// receive window fills) does not hold the server: its slot is released and
// the server closes the connection within the stream's write deadline.
func TestStalledStreamConnectionIsReleased(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the stream write deadline (10 s)")
	}
	e := newEnv(t)
	tok := e.login()
	conn, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(e.port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.(*net.TCPConn).SetReadBuffer(4096)
	fmt.Fprintf(conn, "GET /api/v1/stream HTTP/1.1\r\nHost: 127.0.0.1:%d\r\nAuthorization: %s\r\n\r\n", e.port, authz(tok))
	status, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.Contains(status, " 200 ") {
		t.Fatalf("stream: %q %v", status, err)
	}
	clients := func() int { e.s.hub.mu.Lock(); defer e.s.hub.mu.Unlock(); return len(e.s.hub.clients) }
	// The client reads nothing more; the server keeps sending.
	big := bytes.Repeat([]byte("x"), 64<<10)
	stalled := time.Now()
	for i := 0; clients() > 0; i++ {
		if time.Since(stalled) > 30*time.Second {
			t.Fatal("stalled client still subscribed after 30 s")
		}
		e.s.hub.mu.Lock()
		e.s.hub.broadcast(message{id: int64(1_000_000 + i), event: "aheadloop", data: big})
		e.s.hub.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	// Still not reading: the blocked write hits its deadline, the handler
	// returns and the server closes the connection. Reading afterwards gets
	// what was buffered, then the end of the connection, not more data.
	time.Sleep(15 * time.Second)
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	n, err := io.Copy(io.Discard, conn)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("connection still open %s after the client stalled (read %d bytes)", time.Since(stalled).Round(time.Second), n)
	}
	t.Logf("slot released and connection closed %s after the client stalled", time.Since(stalled).Round(time.Second))
	// Every slot is usable again.
	for i := 0; i < maxClients; i++ {
		_, stop := e.stream(tok, 0)
		defer stop()
	}
}
