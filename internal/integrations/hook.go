package integrations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mihnk/aheadloop/internal/api"
	"github.com/mihnk/aheadloop/internal/config"
	"github.com/mihnk/aheadloop/internal/engine"
	"github.com/mihnk/aheadloop/internal/feedback"
	"github.com/mihnk/aheadloop/internal/gate"
)

// Client is the daemon API used by hooks (api.Client implements it).
type Client interface {
	Do(ctx context.Context, method, path string, in, out any) error
}

// MaxPayload bounds hook input read from stdin.
const MaxPayload = 1 << 20

// Payload is the subset of provider hook input Aheadloop uses. Claude Code
// and Codex use the same field names for these.
type Payload struct {
	SessionID      string `json:"session_id"`
	Cwd            string `json:"cwd"`
	HookEventName  string `json:"hook_event_name"`
	Source         string `json:"source"`
	ToolName       string `json:"tool_name"`
	ToolUseID      string `json:"tool_use_id"`
	StopHookActive bool   `json:"stop_hook_active"`
	AgentID        string `json:"agent_id"`
	AgentType      string `json:"agent_type"`
	TurnID         string `json:"turn_id"`
	PromptID       string `json:"prompt_id"`
	Reason         string `json:"reason"`
}

var providerEvent = map[string]string{
	EvSessionStart: "SessionStart", EvPostToolUse: "PostToolUse", EvStop: "Stop",
	EvSubagentStart: "SubagentStart", EvSubagentStop: "SubagentStop", EvSessionEnd: "SessionEnd",
}

func validID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == ':') {
			return false
		}
	}
	return true
}

// ParsePayload reads and validates hook input. It rejects oversized,
// malformed or mis-wired input (an event name that does not match the
// configured hook).
func ParsePayload(provider, event string, r io.Reader) (Payload, error) {
	var p Payload
	if provider != ClaudeCode && provider != Codex {
		return p, fmt.Errorf("unknown provider %q", provider)
	}
	want, ok := providerEvent[event]
	if !ok {
		return p, fmt.Errorf("unknown hook event %q", event)
	}
	b, err := io.ReadAll(io.LimitReader(r, MaxPayload+1))
	if err != nil {
		return p, err
	}
	if len(b) > MaxPayload {
		return p, errors.New("hook input larger than 1 MiB")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&p); err != nil {
		return p, fmt.Errorf("hook input is not a JSON object: %w", err)
	}
	if p.HookEventName != "" && p.HookEventName != want {
		return p, fmt.Errorf("hook configured for %s received %s", want, p.HookEventName)
	}
	if !validID(p.SessionID) {
		return p, errors.New("hook input has no valid session_id")
	}
	if p.Cwd != "" && !filepath.IsAbs(p.Cwd) {
		return p, errors.New("hook input cwd is not absolute")
	}
	for _, s := range []*string{&p.ToolUseID, &p.AgentID, &p.TurnID, &p.PromptID} {
		if !validID(*s) {
			*s = ""
		}
	}
	if len(p.ToolName) > 128 {
		p.ToolName = ""
	}
	return p, nil
}

// ChangeTool reports whether a tool can change workspace files.
func ChangeTool(provider, tool string) bool {
	switch provider {
	case ClaudeCode:
		switch tool {
		case "Edit", "Write", "NotebookEdit", "MultiEdit", "Bash":
			return true
		}
	case Codex:
		switch tool {
		case "Bash", "apply_patch", "Edit", "Write":
			return true
		}
	}
	return false
}

// FindRoot walks up from dir to the nearest aheadloop.json.
func FindRoot(dir string) (string, bool) {
	d, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	for {
		if fi, err := os.Stat(filepath.Join(d, config.FileName)); err == nil && !fi.IsDir() {
			return d, true
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", false
		}
		d = parent
	}
}

// HookOptions configure one hook invocation.
type HookOptions struct {
	Provider string
	Event    string
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Client   Client
	Getenv   func(string) string
	// Watch makes post-tool-use wait (in the background, from the agent's
	// point of view) for the verification of the change and report a
	// required failure.
	Watch        bool
	WatchTimeout time.Duration // default 840 s (below the 900 s hook timeout)
	WaitTimeout  time.Duration // completion boundary wait, default 300 s
	Mode         string        // block (default) | report
	MaxBlocks    int           // default 3
	Log          func(format string, a ...any)
}

func (o *HookOptions) defaults() {
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.WatchTimeout <= 0 {
		o.WatchTimeout = 840 * time.Second
	}
	if o.WaitTimeout <= 0 {
		o.WaitTimeout = 300 * time.Second
	}
	if o.MaxBlocks <= 0 {
		o.MaxBlocks = 3
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	if o.Mode == "" {
		o.Mode = "block"
	}
}

// Context and reason sizes stay well below the providers' caps (Claude
// Code 10,000 characters; Codex about 2,500 tokens).
const (
	maxContext = 3000
	maxReason  = 3500
)

// RunHook handles one hook invocation and returns the process exit code.
// It never blocks the agent because of an Aheadloop problem: invalid input,
// an unreachable daemon or any internal error results in exit 0 with no
// decision (and a log line). Exit 2 is used only for a deliberate
// asynchronous failure report to Claude Code (asyncRewake).
func RunHook(o HookOptions) (code int) {
	o.defaults()
	start := time.Now()
	defer func() {
		if r := recover(); r != nil {
			o.Log("%s %s: panic: %v", o.Provider, o.Event, r)
			code = 0
		}
	}()
	p, err := ParsePayload(o.Provider, o.Event, o.Stdin)
	if err != nil {
		o.Log("%s %s: ignored input: %v", o.Provider, o.Event, err)
		return 0
	}
	cwd := p.Cwd
	if cwd == "" && o.Provider == ClaudeCode {
		cwd = o.Getenv("CLAUDE_PROJECT_DIR")
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	root, ok := FindRoot(cwd)
	if !ok {
		o.Log("%s %s: %s is not inside an Aheadloop project; nothing to do", o.Provider, o.Event, cwd)
		return 0
	}
	h := &hook{o: o, p: p, root: root}
	code, err = h.run()
	if err != nil {
		if errors.Is(err, api.ErrUnavailable) {
			remote := err != api.ErrUnavailable // a remote client's error names the central server
			switch {
			case o.Event == EvSessionStart && remote:
				h.emit(map[string]any{"systemMessage": "Aheadloop: " + clip(err.Error(), 300) + " This session is not verified."})
			case o.Event == EvStop && remote:
				// Never a local fallback and never a pass: the server decides.
				h.emit(map[string]any{"systemMessage": "Aheadloop: NOT VERIFIED. " + clip(err.Error(), 300)})
			case o.Event == EvSessionStart:
				h.emit(map[string]any{"systemMessage": "Aheadloop: the daemon is not running, so this session is not verified (start it with: aheadloop daemon start)."})
			case o.Event == EvStop:
				h.emit(map[string]any{"systemMessage": "Aheadloop: NOT VERIFIED. The daemon is not reachable, so the current workspace was not checked (aheadloop daemon start; aheadloop verify)."})
			}
			o.Log("%s %s: daemon unavailable", o.Provider, o.Event)
			return 0
		}
		if o.Event == EvStop {
			// Never silent: a completion that could not be evaluated is
			// reported as unverified (the agent is still allowed to finish).
			h.emit(map[string]any{"systemMessage": "Aheadloop: NOT VERIFIED. The completion check could not run (" + clip(err.Error(), 200) + "); see " + "aheadloop doctor."})
		}
		o.Log("%s %s: %v", o.Provider, o.Event, err)
		return 0
	}
	o.Log("%s %s: ok (%s, exit %d)", o.Provider, o.Event, time.Since(start).Round(time.Millisecond), code)
	return code
}

type hook struct {
	o    HookOptions
	p    Payload
	root string
	sess *engine.Session
}

func (h *hook) call(timeout time.Duration, method, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return h.o.Client.Do(ctx, method, path, in, out)
}

func (h *hook) emit(v any) {
	b, _ := json.Marshal(v)
	h.o.Stdout.Write(append(b, '\n'))
}

func (h *hook) attach() (*engine.AttachResult, error) {
	var res engine.AttachResult
	err := h.call(5*time.Second, "POST", "/v1/integrations/attach", engine.AttachInput{
		Provider: h.o.Provider, ProviderSession: h.p.SessionID, Workspace: h.root, Source: h.p.Source,
		Developer: h.o.Getenv("USER")}, &res)
	if err != nil {
		return nil, err
	}
	h.sess = res.Session
	return &res, nil
}

func (h *hook) run() (int, error) {
	switch h.o.Event {
	case EvSessionStart:
		return h.sessionStart()
	case EvPostToolUse:
		return h.postToolUse()
	case EvStop:
		return h.stop()
	case EvSubagentStart, EvSubagentStop:
		if _, err := h.attach(); err != nil {
			return 0, err
		}
		if h.p.AgentID == "" {
			return 0, nil
		}
		ev := "start"
		if h.o.Event == EvSubagentStop {
			ev = "stop"
		}
		return 0, h.call(3*time.Second, "POST", "/v1/integrations/child", engine.ChildInput{Session: h.sess.ID, AgentID: h.p.AgentID, Type: h.p.AgentType, Event: ev}, nil)
	case EvSessionEnd:
		// Budget: Claude Code 1.5 s (raised to the hook timeout), Codex 1 s
		// by default. Find, never create, then end without cancelling work.
		var s engine.Session
		if err := h.call(800*time.Millisecond, "POST", "/v1/integrations/find", api.FindBody{Provider: h.o.Provider, ProviderSession: h.p.SessionID, Workspace: h.root}, &s); err != nil {
			var ae *api.Error
			if errors.As(err, &ae) && ae.Code == api.CodeNotFound {
				return 0, nil
			}
			return 0, err
		}
		return 0, h.call(800*time.Millisecond, "POST", "/v1/sessions/"+s.ID+"/end", api.SessionEnd{}, nil)
	}
	return 0, fmt.Errorf("unsupported event %q", h.o.Event)
}

func (h *hook) sessionStart() (int, error) {
	res, err := h.attach()
	if err != nil {
		return 0, err
	}
	s := res.Session
	if f := h.o.Getenv("CLAUDE_ENV_FILE"); f != "" && h.o.Provider == ClaudeCode {
		// Lets `aheadloop` commands the agent runs through Bash find this
		// session without flags.
		if fh, err := os.OpenFile(f, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			fmt.Fprintf(fh, "export AHEADLOOP_SESSION=%s\n", s.ID)
			fh.Close()
		}
	}
	var ctx, msg string
	if !res.PolicyApproved {
		ctx = fmt.Sprintf("Aheadloop is installed in this workspace (session %s), but project %q has no approved verification policy, so nothing is verified yet. Approving aheadloop.json is the developer's decision (aheadloop policy approve); agents do not approve policies.", s.ID, s.ProjectID)
		msg = "Aheadloop: no approved policy for this project; run `aheadloop policy diff` and `aheadloop policy approve` to enable verification."
	} else {
		ctx = fmt.Sprintf("Aheadloop verification is active for this workspace (session %s, project %s, policy %s). "+
			"After file changes settle, Aheadloop verifies the workspace in the background and reports required-check failures. "+
			"When you finish, the required checks are evaluated for the exact current workspace content; a failure is reported back with file locations and log excerpts. "+
			"Optional checks never fail the gate. To confirm that the workspace as it is now passes, run `%[4]s verify --session %[1]s` (blocks; exit 0 means every required check passed for exactly the current content under the approved policy, and it shares verification already running for that content). `%[4]s feedback --session %[1]s` explains the latest result; `%[4]s wait` only waits for the latest request, which can predate your last edit. "+
			"Changes to aheadloop.json take effect only after the developer approves them.",
			s.ID, s.ProjectID, res.PolicyRevision, cliName())
	}
	out := map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "SessionStart", "additionalContext": clip(ctx, maxContext)}}
	if msg != "" {
		out["systemMessage"] = msg
	}
	h.emit(out)
	return 0, nil
}

// cliName is how the agent should invoke aheadloop: the bare name when it
// resolves to this executable on PATH, otherwise the absolute path.
func cliName() string {
	self, err := os.Executable()
	if err != nil {
		return "aheadloop"
	}
	if r, err := filepath.EvalSymlinks(self); err == nil {
		self = r
	}
	if p, err := exec.LookPath("aheadloop"); err == nil {
		if r, err := filepath.EvalSymlinks(p); err == nil && r == self {
			return "aheadloop"
		}
	}
	if strings.ContainsAny(self, " '\"$`") {
		return "aheadloop"
	}
	return self
}

func (h *hook) postToolUse() (int, error) {
	if !ChangeTool(h.o.Provider, h.p.ToolName) {
		return 0, nil
	}
	if _, err := h.attach(); err != nil {
		return 0, err
	}
	var ch engine.ChangeResult
	err := h.call(5*time.Second, "POST", "/v1/integrations/change", engine.ChangeInput{
		Session: h.sess.ID, Source: h.o.Provider + ":PostToolUse:" + h.p.ToolName, Dedup: h.p.ToolUseID}, &ch)
	if err != nil {
		var ae *api.Error
		if errors.As(err, &ae) && ae.Code == api.CodeSessionEnded {
			return 0, nil
		}
		return 0, err
	}
	if !h.o.Watch || ch.Duplicate {
		return 0, nil
	}
	var w engine.WatchResult
	err = h.call(h.o.WatchTimeout+10*time.Second, "POST", "/v1/integrations/watch", api.WatchBody{Session: h.sess.ID, Token: ch.Token, TimeoutSeconds: int(h.o.WatchTimeout.Seconds())}, &w)
	if err != nil {
		return 0, err
	}
	if w.Status == engine.WatchPassed && w.Request != nil {
		// A short positive signal through the same channel, only for the
		// workspace as it is now: a pass of a snapshot the agent has since
		// changed is never announced (stale success). Delivery for exit-0
		// async output depends on the provider (see AGENT_INTEGRATION.md).
		fb, err := h.feedback(w.Request.ID)
		if err != nil || fb.AppliesToCurrent == nil || !*fb.AppliesToCurrent {
			return 0, nil
		}
		// ...and only under the policy approved now: a pass under a revision
		// that has since been replaced or withdrawn is never announced.
		if cur, err := h.attach(); err != nil || !cur.PolicyApproved || cur.PolicyRevision != w.Request.PolicyRevision {
			return 0, nil
		}
		text := fmt.Sprintf("Aheadloop background verification: required checks passed for the current workspace (snapshot %s, policy %s, request %s). The completion gate is re-evaluated for the exact workspace when you finish.",
			short(w.Request.Snapshot), w.Request.PolicyRevision, w.Request.ID)
		h.emit(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PostToolUse", "additionalContext": text}})
		return 0, nil
	}
	if w.Status != engine.WatchFailed || w.Request == nil {
		return 0, nil
	}
	fb, err := h.feedback(w.Request.ID)
	if err != nil {
		return 0, err
	}
	if fb.AppliesToCurrent != nil && !*fb.AppliesToCurrent {
		return 0, nil // already outdated: the next verification will report
	}
	text := "Aheadloop background verification: required checks FAILED for the workspace after your recent changes.\n" + fb.Text(maxContext-120)
	switch h.o.Provider {
	case ClaudeCode:
		// asyncRewake: exit 2 wakes Claude; stderr becomes a system reminder.
		fmt.Fprintln(h.o.Stderr, text)
		return 2, nil
	default:
		// Codex async hooks deliver additionalContext at the next safe point.
		h.emit(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PostToolUse", "additionalContext": clip(text, maxContext)}})
		return 0, nil
	}
}

func (h *hook) feedback(req string) (*feedback.Feedback, error) {
	var fb feedback.Feedback
	err := h.call(30*time.Second, "POST", "/v1/feedback", engine.FeedbackInput{Session: h.sess.ID, Request: req}, &fb)
	return &fb, err
}

func (h *hook) stop() (int, error) {
	if _, err := h.attach(); err != nil {
		return 0, err
	}
	corr := h.p.TurnID
	if corr == "" {
		corr = h.p.PromptID
	}
	var b engine.BoundaryResult
	err := h.call(h.o.WaitTimeout+90*time.Second, "POST", "/v1/integrations/boundary", engine.BoundaryInput{
		Session: h.sess.ID, TimeoutSeconds: int(h.o.WaitTimeout.Seconds()), MaxBlocks: h.o.MaxBlocks, Block: h.o.Mode != "report", Correlation: corr}, &b)
	if err != nil {
		return 0, err
	}
	if b.Decision == engine.DecisionBlock && b.Feedback != nil {
		reason := "Aheadloop: the required verification gate FAILED for the current workspace, so the task is not verified yet. " +
			"Fix the required failures below and then finish again; Aheadloop re-verifies the workspace automatically.\n\n" + b.Feedback.Text(maxReason-300)
		h.emit(map[string]any{"decision": "block", "reason": clip(reason, maxReason)})
		return 0, nil
	}
	h.emit(map[string]any{"systemMessage": boundaryMessage(&b)})
	return 0, nil
}

func boundaryMessage(b *engine.BoundaryResult) string {
	if b.Gate == nil {
		return "Aheadloop: NOT VERIFIED. " + b.Why + "."
	}
	snap := short(b.Gate.Snapshot)
	switch b.Gate.State {
	case gate.Passed:
		return fmt.Sprintf("Aheadloop: VERIFIED. Required checks passed for the current workspace (snapshot %s, approved policy %s).", snap, b.Gate.PolicyRevision)
	case gate.Failed:
		return fmt.Sprintf("Aheadloop: NOT VERIFIED. Required gate FAILED for the current workspace (%s). Details: aheadloop feedback --session %s", b.Why, b.Gate.Session)
	case gate.Pending:
		return "Aheadloop: NOT VERIFIED YET. Verification is still running for the current workspace (gate pending); check later with: aheadloop gate --session " + b.Gate.Session
	}
	return "Aheadloop: NOT VERIFIED. Gate unknown for the current workspace (" + b.Why + ")."
}

func short(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n - 1
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return strings.TrimRight(s[:cut], " \n") + "…"
}
