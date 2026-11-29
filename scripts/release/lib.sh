# shellcheck shell=bash disable=SC2034
# Shared by scripts/release-build.sh and scripts/release-image.sh
# (docs/releasing.md). Sourced, not run.
#
# Release inputs come from a staging copy of exactly the files a commit of
# this checkout would contain (tracked and untracked files that are not
# ignored), never from the working directory itself: ignored local state,
# private files and earlier build output cannot reach a release artifact.

ROOT=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)

die() {
  echo "release: $*" >&2
  exit 1
}

sha256() { # sha256 FILE... -> "<hex>  <file>" lines
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$@"; else shasum -a 256 "$@"; fi
}

# check_version V: a SemVer 2 version without a leading v, the same in the
# Helm chart (version and appVersion) and the web console package.
check_version() {
  local v=$1
  [[ $v =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || die "version $v is not SemVer (e.g. 0.1.0-alpha.1; no leading v)"
  local chart=$ROOT/deploy/helm/aheadloop/Chart.yaml
  grep -qx "version: $v" "$chart" || die "deploy/helm/aheadloop/Chart.yaml version is not $v"
  grep -qx "appVersion: \"$v\"" "$chart" || die "deploy/helm/aheadloop/Chart.yaml appVersion is not \"$v\""
  grep -q "^  \"version\": \"$v\",$" "$ROOT/frontend/package.json" || die "frontend/package.json version is not $v"
}

# source_state [--release V]: sets COMMIT, TREE_STATE (clean|modified),
# SOURCE_DATE_EPOCH and RELEASE. Nothing is guessed: without a commit,
# COMMIT and TREE_STATE stay empty and SOURCE_DATE_EPOCH must be given.
source_state() {
  COMMIT="" TREE_STATE="" RELEASE=""
  git -C "$ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1 || die "$ROOT is not a Git checkout"
  if git -C "$ROOT" rev-parse -q --verify HEAD >/dev/null; then
    COMMIT=$(git -C "$ROOT" rev-parse HEAD)
    if [ -n "$(git -C "$ROOT" status --porcelain)" ]; then TREE_STATE=modified; else TREE_STATE=clean; fi
    : "${SOURCE_DATE_EPOCH:=$(git -C "$ROOT" log -1 --format=%ct HEAD)}"
  fi
  [ -n "${SOURCE_DATE_EPOCH:-}" ] || die "no commit: set SOURCE_DATE_EPOCH"
  export SOURCE_DATE_EPOCH
  if [ "${1:-}" = --release ]; then
    [ "$TREE_STATE" = clean ] || die "a release build needs a clean checkout (commit or stash every change first)"
    git -C "$ROOT" tag --points-at HEAD | grep -qx "v$2" || die "a release build needs HEAD tagged v$2"
    RELEASE=true
  fi
}

# stage DIR: copy the files a commit would contain into DIR (absent or
# empty). Deleted tracked files are skipped.
stage() {
  local dir=$1
  mkdir -p "$dir"
  [ -z "$(ls -A "$dir")" ] || die "staging directory $dir is not empty"
  (cd "$ROOT" && git ls-files -z --cached --others --exclude-standard |
    while IFS= read -r -d '' f; do [ -f "$f" ] && printf '%s\0' "$f"; done |
    tar -c --null -T - -f -) | tar -x -C "$dir" -f -
  [ -f "$dir/go.mod" ] && [ -f "$dir/LICENSE" ] || die "staging copy is incomplete"
}

# source_digest DIR: SHA-256 of the sorted "<sha256>  <path>" list of every
# file in DIR (identifies exactly the staged source).
source_digest() {
  (cd "$1" && find . -type f | LC_ALL=C sort | while IFS= read -r f; do sha256 "$f"; done) | sha256 | cut -d' ' -f1
}

# sums DIR: SHA256SUMS over every other regular file in DIR.
sums() {
  local tmp
  tmp=$(mktemp)
  (cd "$1" && find . -maxdepth 1 -type f ! -name SHA256SUMS | sed 's|^\./||' | LC_ALL=C sort |
    while IFS= read -r f; do sha256 "$f"; done) >"$tmp"
  mv "$tmp" "$1/SHA256SUMS" && chmod 0644 "$1/SHA256SUMS"
}

# out_dir DIR: create the output directory; never inside docs/.
out_dir() {
  mkdir -p "$1"
  local abs
  abs=$(cd "$1" && pwd -P)
  case "$abs" in "$ROOT"/docs | "$ROOT"/docs/*) die "refusing to write release output into docs/" ;; esac
  echo "$abs"
}
