# Agent integrations

Aheadloop connects to coding agents through the hook mechanisms the agents already provide.
Each hook runs `aheadloop hook <provider> <event>`, which reads the provider's JSON on stdin,
turns it into Aheadloop operations against the local daemon (or the central server in remote
mode) and prints provider-specific output. A provider is a payload parser, an output renderer
and an installer (`internal/integrations`); there is no plugin framework.

## Install

```bash
aheadloop integration list                               # detected agents, project status
aheadloop integration list --capabilities                # capability matrix
aheadloop integration install claude-code                # .claude/settings.local.json
aheadloop integration install claude-code --scope project   # .claude/settings.json (shared with the team)
aheadloop integration install codex                      # .codex/hooks.json
aheadloop integration install generic                    # instructions block in AGENTS.md
aheadloop integration status
aheadloop integration uninstall claude-code|codex|generic
```

Install options:

| Flag | Default | Meaning |
| --- | --- | --- |
| `--dry-run`, `--diff` | | show the changes; write nothing (`--dry-run`) |
| `--stop-mode` | `block` | completion boundary: `block`, or `report` (observe only, never blocks) |
| `--stop-timeout` | 5m | how long the completion boundary waits for required checks |
| `--max-blocks` | 3 | consecutive completion blocks before the agent may finish anyway |
| `--binary` | this executable | the `aheadloop` binary the hooks call |

After installing:

- **Claude Code:** start a new session. Interactive sessions run project hooks only after the
  workspace trust dialog is accepted.
- **Codex:** project hooks load only when the project is trusted in your Codex configuration
  and each hook has been reviewed (`/hooks`). Any change to a hook definition needs another
  review. `aheadloop doctor` reads (never writes) the Codex configuration to report this.
- **Generic:** a CLI agent that reads `AGENTS.md` can follow the inserted instructions
  (`verify --async`, `verify`, `feedback`, `gate`). Not exercised with a specific agent.

Installer guarantees (tested):

- Project-local only. Nothing global is written: no `~/.claude`, no `~/.codex`, no Codex trust
  state.
- Unrelated keys, their order and values, and other hooks are kept. A file that is not valid
  JSON is never overwritten.
- Every modifying write first saves `<file>.aheadloop-backup-<UTC timestamp>` (mode 0600).
  Writes are atomic.
- Installing again is idempotent; stale Aheadloop entries (for example from another binary
  path) are replaced. Uninstall removes only Aheadloop's own entries.
- Hooks call the absolute path of the installing binary. Claude Code uses the exec form (no
  shell); Codex gets a shell-quoted command. A non-default home is passed as `--home`.

## What the hooks do

| Provider event | Aheadloop operation |
| --- | --- |
| SessionStart | attach: find or create the session for (provider, provider session id, workspace root) and give the agent context (session id, policy, commands). Claude Code also gets `AHEADLOOP_SESSION` through `CLAUDE_ENV_FILE`. |
| PostToolUse (edits and shell commands) | change: report a possible workspace change, then watch the verification that covers it, in the background |
| Stop | completion boundary: verify the current workspace, wait (bounded), evaluate the gate, block or allow |
| SubagentStart / SubagentStop | record a child of the parent session |
| SessionEnd | end the session (its requests keep running) |

The workspace root is the nearest directory at or above the hook's working directory that
contains `aheadloop.json`.

### Change coordination

Change signals are coalesced per session: one verification starts after `--debounce` (daemon
flag, default 1.5 s) of quiet, at most `--debounce-max` (default 10 s) after the first signal of a
burst. The daemon then hashes the workspace without copying it; if the content equals the
session's latest request, nothing new is submitted. Each session has at most one pending timer
and one capture in flight. Every shell command counts as a possible change; hashing filters out
commands that changed nothing.

### Early failure feedback

The PostToolUse hook watches its change in the background. Only the newest watcher stays alive.
If the covering verification fails a required check, exactly one watcher reports it:

- Claude Code: exit 2 with the feedback on stderr; `asyncRewake` wakes the agent.
- Codex: `additionalContext`, delivered at the next safe point.

Feedback that no longer applies to the workspace is not delivered. A passing result is reported
at most once, as context, and only when:

- every required check passed (an errored, skipped or cancelled required check is not a pass);
- the request still covers the workspace as it is now;
- its policy revision is the one approved now.

The message names the snapshot, the approved policy revision and the request. A pass of content
the agent has changed since, or under a policy that was replaced, is never reported (no stale
success).

### Confirming success during a task

Background success notices are best effort. Claude Code delivers the output of a background
(async) hook that exits 0 at a later turn, if at all, and ends background hooks when a `claude -p`
session ends. In real `claude -p` sessions the agents finished before a background pass reached
them. Success is therefore never something an agent should wait for passively. The supported
ways to learn it are:

- **Ask synchronously:** `aheadloop verify --session <id>` blocks until the required checks
  finish for exactly the current workspace content under the approved policy. Exit 0 means
  passed. It shares verification already running for that content, so asking costs no second
  run. The SessionStart context tells the agent this command.
- **Finish:** the completion boundary (Stop) evaluates the gate for the exact current content and
  reports `VERIFIED` or `NOT VERIFIED`, or blocks with the failures. This is the authoritative
  answer.

`aheadloop wait` waits for the session's latest request, which can predate the agent's last
edit; it is not a confirmation of the current workspace.

### Completion boundary

At Stop, Aheadloop verifies the current workspace content (reusing the latest request when it
covers that content), waits for the required checks up to `--stop-timeout`, evaluates the gate
for exactly that content and decides:

- failed gate, workspace changed since the last block, fewer than `--max-blocks` consecutive
  blocks: **block**, with concise feedback as the reason;
- failed again on an unchanged workspace: allow, with a status message (the agent did not or
  could not fix it);
- pending (timeout) or unknown (for example an infrastructure error): allow, with a status
  message. Aheadloop does not trap an agent on something it cannot fix;
- `--stop-mode report`: never block.

Every boundary is recorded on the session. A session that ends without a passed completion gate
is shown as unverified. The boundary is a workflow mechanism, not a security control: an agent
running as the developer can disable hooks or end its session.

Codex turns a block reason into a continuation prompt and has no built-in continuation limit,
so `--max-blocks` is the only bound there.

### Failure handling

A hook never breaks the agent. Invalid or oversized (more than 1 MiB) input, a directory that is
not an Aheadloop project, an unreachable daemon or server and internal errors end with exit 0 and
no decision. With the daemon down, SessionStart warns and Stop reports "NOT VERIFIED". Every
invocation is logged to `$AHEADLOOP_HOME/hooks.log` (0600, rotated at 1 MiB).

## Feedback protocol

`aheadloop feedback` returns what the latest verification says and whether it still applies to
the workspace:

```bash
aheadloop feedback               # bounded text (--max-chars, default 4000)
aheadloop feedback --json        # aheadloop.feedback/v1 document
aheadloop feedback --gate        # also evaluate the gate for the current workspace
```

Exit codes: 0 for `passed` or `none`, 1 for `failed`, 4 for `pending` or `incomplete`. The
document carries the request, snapshot and policy revision, the result for required checks,
`applies_to_current` (false when the workspace changed since), failed required and optional
checks with a failure class, file locations that resolve to exactly one file of the verified
snapshot, a bounded excerpt, and `next_action`.

Check output is untrusted data: it is stripped of control sequences, redacted for common
credential formats (best effort), size-bounded and labelled as data, never instructions.
Specification: [AGENT_FEEDBACK_PROTOCOL](architecture/AGENT_FEEDBACK_PROTOCOL.md).

## Policy approval

Agents must not approve policies. Hooks have no code path that approves, and the daemon rejects
approval requests whose source is a hook or integration. In standalone mode an agent running as
the same OS user can still run `aheadloop policy approve` itself; approval prevents silent and
accidental changes and leaves an audit record, it is not a boundary against a deliberate
same-user process. In remote mode, approval needs an administrator credential or a developer
credential issued with `--allow-approve`; keep such credentials out of agent workspaces.

## Tested coverage

Integrations were exercised with real agents in non-interactive mode only:

- **Claude Code 2.1.329** (`claude -p`), with release `0.1.0-alpha.1`: session association,
  change detection, early failure feedback that the agent acted on, the completion check allowing
  a passed gate, and session end. Completion blocking, and resume after the agent process was
  killed, were observed with earlier development builds.
- **Codex CLI 0.167.0-alpha.3.2** (`codex exec`), with release `0.1.0-alpha.1`: session
  association, change detection after shell and `apply_patch` edits, early failure feedback that
  the agent acted on, the completion check allowing a passed gate, and session end. Completion
  blocking (a failed gate blocking the stop, then allowing it after the fix) was observed with an
  earlier development build. These runs used `--dangerously-bypass-hook-trust` for the single
  invocation; the project trust and `/hooks` review that Codex normally requires were not
  exercised. In the `workspace-write` sandbox the agent's own `aheadloop` commands could not reach
  the daemon; the hooks were unaffected.

Not exercised with a real agent: interactive (TUI) sessions, Codex resume and subagent tracking
(unit tests only). The fixture-driven tests in
`test/e2e/integrations_test.go` feed recorded payloads to the real binary; they are not provider
verification. Hook formats change between agent releases: run `aheadloop doctor` after upgrading
an agent.

## Known limitations

- An agent's own shell commands may run in a sandbox that cannot reach the daemon socket (for
  example Codex `workspace-write`). The CLI reports that a sandbox may block it; hooks run outside
  the sandbox and are unaffected.
- In `claude -p`, Claude Code ends async hooks when the session ends, so a background watcher may
  never report; the Stop boundary still evaluates the gate. A background pass is not reliably
  delivered by any provider (see "Confirming success during a task").
- The Stop boundary holds a turn for at most `--stop-timeout`. If verification is slower than the
  agent, use `--stop-mode report` or a shorter timeout.
- Hooks run with the user's permissions. Replacing the installed binary replaces the hook.
