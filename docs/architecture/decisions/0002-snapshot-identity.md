# ADR-0002: Snapshot identity for uncommitted workspaces

Status: implemented (`internal/snapshot`).

## Context

Agents need verification before they commit. A commit id cannot be the only identity, and commit
metadata is not content.

## Options

1. The Git commit id.
2. A Git tree hash of the working tree including untracked, non-ignored files.
3. An Aheadloop manifest: SHA-256 over sorted entries of path, type, executable bit and content
   SHA-256 (or symlink target).

## Decision

Option 3. Git decides file selection in a git work tree (tracked and untracked, not ignored), but
the identity is Aheadloop's manifest hash, so non-git workspaces work the same way and content is
always identified by SHA-256. A per-check identity (ADR-0003) is computed separately. When a
snapshot must be bound to a commit (CI), the commit and its tree are verified against the snapshot
content explicitly (`internal/gitsource`).

## Consequences

- Works with uncommitted and untracked files; timestamps and ownership do not affect identity.
- Requires explicit rules for ignored files, submodules, symlinks, modes and secret exclusions
  (documented in [EXECUTION_MODEL](../EXECUTION_MODEL.md)).
- Hashing a workspace has a cost; agent integrations debounce changes and skip captures whose
  content did not change.
