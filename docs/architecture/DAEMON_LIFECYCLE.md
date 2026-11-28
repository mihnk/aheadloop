# Daemon lifecycle

## Home layout (`$AHEADLOOP_HOME`, default `~/.aheadloop`, mode 0700)

```
run/aheadloop.sock     API socket (0600)
run/daemon.lock        exclusive flock: one daemon per home
run/daemon.pid
run/ui.lock, ui.sock   one web console per home; ui.sock hands out new sign-in links (0600)
daemon.log             daemon output when started with `daemon start`
hooks.log              agent hook invocations (0600, rotated at 1 MiB)
state/                 records (sessions, requests, attempts, evidence, policies, projects,
                       artifacts, results), state/wal/ journal, state/FORMAT, state/LOCK
snapshots/<hash>/      snapshot manifests; snapshots/.cas/ the content-addressed object store
work/<attempt>/        private execution copies, deleted after each attempt
logs/<attempt>.log     execution output
caches/v2/...          dependency cache instances
events/events.jsonl    event log (+ 5 rotated files, 10 MiB each)
```

## Start

`aheadloop daemon start` re-executes the binary as `aheadloop daemon run` in a new session,
redirects its output to `daemon.log` and waits for the socket to answer (`--timeout`, default
30 s). Startup:

1. Create the home and run directories (0700).
2. Take the exclusive lock; if another daemon holds it, exit with code 7.
3. Open the store (replaying the journal), the snapshot store and the event log.
4. Check that Docker is reachable. If not, log a warning and continue; executions fail with
   `error` until Docker is available.
5. Recover (below).
6. Remove a stale socket (safe: the lock is held), listen with umask 0177, chmod 0600.
7. Write the pid file and emit `daemon.started`.

## Stop

`aheadloop daemon stop` (or SIGINT/SIGTERM):

1. Stop accepting new work.
2. Interrupt every active request. Running containers are force-removed; their attempts and
   evidence are `interrupted`, never `passed`.
3. Release waiters with `request_ended`, drain HTTP connections, close the event log, remove the
   socket and pid file, release the lock.

`--drain` rejects new sessions, requests and change signals and lets active requests finish for up
to `--timeout` before interrupting the rest. `--force` sends SIGKILL if the daemon has not stopped
in time; unfinished work becomes `interrupted` at the next start.

## Crash recovery

After SIGKILL, a panic or a power loss, startup:

1. Replays the journal; loads records. Corrupt record files are reported (`storage.corrupt`) and
   skipped. Evidence whose seal does not verify is ignored. Policy revisions and project records
   are verified against their content.
2. Interrupts unfinished work: queued or running attempts and active requests become
   `interrupted`. No result is invented and nothing is re-run automatically.
3. Removes containers labelled with this home's instance (including orphans of the crashed
   daemon) and the contents of `work/` (the directory itself is kept, because removing a
   bind-mount source can confuse Docker Desktop's file sharing).
4. Reloads the newest 5,000 events. Sequence numbers continue; a torn final line is truncated;
   malformed lines are skipped and counted.
5. Emits `daemon.recovered` with counts, then runs retention.

Tested end to end: the daemon is killed with `kill -9` while a container runs and restarted; the
request is `interrupted`, the orphaned container is gone and the gate is `unknown`.

## Requests versus client connections

| Event | Effect |
| --- | --- |
| `verify --async` returns | the request continues |
| CLI killed or Ctrl-C during `wait` or synchronous `verify` | the wait ends (`disconnected`); the request continues; exit 130 |
| `wait --timeout` expires | the wait ends; the request continues; exit 4 |
| `cancel --request` | the request is cancelled; shared executions continue for other consumers |
| new `verify` in the session | earlier active requests nobody is blocked on are superseded |
| hook watcher or Stop boundary disconnected | the watch or wait ends; nothing is cancelled |
| `session end` | the session ends; its requests continue unless `--cancel-pending` |

A submitted request finishes snapshot capture even if the client disconnects mid-call.

## Retention and bounds

| What | Removed when |
| --- | --- |
| Finished requests, attempts, logs, evidence | older than `--retention` (default 168 h), unless still referenced by a stored result |
| Ended sessions | older than `--retention` |
| Snapshots | not referenced by a retained request and older than `--retention`, or beyond `--max-snapshots` (oldest unreferenced first); never while held by a capture |

Retention runs at startup and every hour. Other bounds: 5,000 retained requests, 64 active
sessions (`--max-sessions`), 256 active requests (8 per session), the execution queue
(`--max-queue`), 200 approval history entries per project, 64 subagents per session.
