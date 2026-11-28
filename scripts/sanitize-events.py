#!/usr/bin/env python3
"""Sanitise an Aheadloop event export for retention as evidence.

Usage: aheadloop --json events --limit 5000 > raw.json
       python3 -I scripts/sanitize-events.py raw.json > trace.jsonl

Kept: sequence, time offset from the first event, type, opaque ids, check
names and a whitelist of numeric/enumerated data. Dropped: absolute times,
paths (workspace), actor/developer/agent labels, provider session ids,
correlation ids, reasons (they can contain output) and pids.
"""
import json
import re
import sys
from datetime import datetime

KEEP_DATA = {"outcome", "exit_code", "duration_ms", "queue_ms", "waited_ms", "trigger", "decision", "gate", "state", "mode",
             "required", "consumers", "checks", "blocked", "kind", "released", "channel", "blocks", "files", "bytes", "reused",
             "policy_mismatch", "blocked_ms", "blocked_declared_ms", "blocked_integration_ms", "blocking_instrumentation", "provider",
             "changes", "skipped", "basis", "interrupted_attempts", "requests", "sessions", "evidence"}
KEEP_TOP = ("type", "project", "session", "request", "attempt", "check", "snapshot")


def ts(s):
    s = s.replace("Z", "+00:00")
    m = re.match(r"(.*?\.)(\d+)(.*)$", s)
    if m:  # older Pythons accept exactly 3 or 6 fractional digits
        s = m.group(1) + (m.group(2) + "000000")[:6] + m.group(3)
    return datetime.fromisoformat(s)


def main(path):
    raw = json.load(open(path))
    events = raw["events"] if isinstance(raw, dict) else raw
    if not events:
        return
    t0 = ts(events[0]["time"])
    for e in events:
        out = {"seq": e["seq"], "t_ms": int((ts(e["time"]) - t0).total_seconds() * 1000)}
        for k in KEEP_TOP:
            if e.get(k):
                out[k] = e[k][:16] if k == "snapshot" else e[k]
        d = {k: v for k, v in (e.get("data") or {}).items() if k in KEEP_DATA and isinstance(v, (int, float, str, bool))}
        if isinstance(d.get("evidence"), str):
            d["evidence"] = "present"
        if d:
            out["data"] = d
        print(json.dumps(out, sort_keys=True))


if __name__ == "__main__":
    main(sys.argv[1])
