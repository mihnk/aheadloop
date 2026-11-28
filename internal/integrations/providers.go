// Package integrations connects coding agents to Aheadloop.
//
// Each supported agent (a "provider") reports lifecycle events through its
// own hook mechanism. This package normalises those events into Aheadloop
// operations (session association, change signals, completion-boundary
// gates, subagent tracking, session end), renders the provider-specific hook
// output, and installs or removes the hook configuration in a project
// without touching anything it did not write.
//
// There is no plugin framework: a provider is a small descriptor plus a
// payload parser and an output renderer.
package integrations

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Provider identifiers.
const (
	ClaudeCode = "claude-code"
	Codex      = "codex"
	Generic    = "generic"
)

// Normalised events.
const (
	EvSessionStart  = "session-start"
	EvPostToolUse   = "post-tool-use"
	EvStop          = "stop"
	EvSubagentStart = "subagent-start"
	EvSubagentStop  = "subagent-stop"
	EvSessionEnd    = "session-end"
)

// Events lists the hook events Aheadloop handles.
var Events = []string{EvSessionStart, EvPostToolUse, EvStop, EvSubagentStart, EvSubagentStop, EvSessionEnd}

// Capability describes how one provider supports one Aheadloop capability.
type Capability struct {
	Name     string `json:"name"`
	Claude   string `json:"claude_code"`
	Codex    string `json:"codex"`
	Generic  string `json:"generic"`
	Verified string `json:"verified"` // where the behaviour was exercised (see docs)
}

// Capabilities is the capability matrix (docs/agent-integrations.md).
var Capabilities = []Capability{
	{"session association", "SessionStart hook; every hook re-associates", "SessionStart hook; every hook re-associates", "aheadloop session start", "real sessions"},
	{"resume", "SessionStart source=resume reactivates the session", "SessionStart source=resume reactivates the session", "reuse the session id", "unit tests; Claude real resume"},
	{"change detection", "PostToolUse Edit|Write|NotebookEdit|MultiEdit|Bash", "PostToolUse Bash|apply_patch", "aheadloop verify --async", "real sessions"},
	{"asynchronous failure feedback", "async PostToolUse watcher; exit 2 with asyncRewake wakes the agent", "async PostToolUse watcher; additionalContext at the next safe point", "aheadloop feedback", "real Claude Code sessions (non-interactive); idle-session wake-up not validated"},
	{"completion gate", "Stop: decision=block with a reason (stop_hook_active, 8-continuation cap)", "Stop: decision=block becomes a continuation prompt (no provider cap)", "aheadloop gate --wait", "real sessions"},
	{"loop protection", "Aheadloop: no re-block on an unchanged workspace, max 3 consecutive blocks", "same (Codex has no built-in cap)", "n/a", "unit tests + real sessions"},
	{"subagents", "SubagentStart/SubagentStop recorded as children", "SubagentStart/SubagentStop recorded as children", "n/a", "unit tests"},
	{"session end", "SessionEnd ends the session (requests continue)", "SessionEnd ends the session (requests continue)", "aheadloop session end", "real sessions"},
	{"session id for CLI commands", "AHEADLOOP_SESSION via CLAUDE_ENV_FILE", "session id in the start context (--session)", ".aheadloop/session", "real sessions"},
	{"hook trust", "interactive: workspace trust dialog; -p trusts the folder", "project trust + per-hook review (/hooks); exec: --dangerously-bypass-hook-trust", "n/a", "documented"},
}

// Detected describes a provider installation found on this machine.
type Detected struct {
	Provider string `json:"provider"`
	Binary   string `json:"binary,omitempty"`
	Version  string `json:"version,omitempty"`
	Error    string `json:"error,omitempty"`
}

// knownCodexPaths are locations used by desktop app bundles (macOS).
var knownCodexPaths = []string{
	"/Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex",
	"/Applications/Codex.app/Contents/Resources/codex",
}

// Detect finds a provider binary and its version (bounded to 5 s).
func Detect(provider string) Detected {
	d := Detected{Provider: provider}
	var candidates []string
	switch provider {
	case ClaudeCode:
		candidates = []string{"claude"}
		if h, err := os.UserHomeDir(); err == nil {
			candidates = append(candidates, filepath.Join(h, ".local", "bin", "claude"), filepath.Join(h, ".claude", "local", "claude"))
		}
	case Codex:
		candidates = append([]string{"codex"}, knownCodexPaths...)
	default:
		return d
	}
	for _, c := range candidates {
		p, err := exec.LookPath(c)
		if err != nil {
			continue
		}
		d.Binary = p
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, err := exec.CommandContext(ctx, p, "--version").Output()
		cancel()
		if err != nil {
			d.Error = "could not run --version: " + err.Error()
		} else {
			d.Version = strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
		}
		return d
	}
	d.Error = "not found on PATH"
	return d
}
