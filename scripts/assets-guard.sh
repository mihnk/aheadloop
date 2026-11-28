#!/usr/bin/env bash
# Generated screenshots and measurement output never land in the repository
# by accident. Scripts call shots_dir/evidence_dir: by default output goes
# to a new temporary directory; AL_SHOTS / AL_EVIDENCE name another target.
# A target inside the repository's docs/ (curated, committed assets) is
# refused unless AL_ALLOW_DOCS_WRITE=1.
_guard_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)

_guard_target() { # _guard_target DIR KIND
  local abs
  mkdir -p "$1"
  abs=$(cd "$1" && pwd -P)
  case "$abs" in
  "$_guard_root"/docs | "$_guard_root"/docs/*)
    if [ "${AL_ALLOW_DOCS_WRITE:-}" != 1 ]; then
      echo "refusing to write $2 into ${abs#"$_guard_root"/}: committed documentation assets are never overwritten by scripts (override: AL_ALLOW_DOCS_WRITE=1)" >&2
      return 1
    fi
    ;;
  esac
  echo "$abs"
}

# shots_dir NAME: AL_SHOTS if set (checked), else a new temporary directory.
shots_dir() {
  if [ -n "${AL_SHOTS:-}" ]; then _guard_target "$AL_SHOTS" screenshots; else mktemp -d "/tmp/al-shots-$1.XXXXXX"; fi
}

# evidence_dir NAME: AL_EVIDENCE if set (checked), else a new temporary directory.
evidence_dir() {
  if [ -n "${AL_EVIDENCE:-}" ]; then _guard_target "$AL_EVIDENCE" evidence; else mktemp -d "/tmp/al-evidence-$1.XXXXXX"; fi
}
