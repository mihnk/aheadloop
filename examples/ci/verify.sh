#!/usr/bin/env bash
# Aheadloop verification from any shell-based pipeline. Expects a clean
# checkout in the current directory and AHEADLOOP_CLIENT_CONFIG naming a
# client configuration of a ci credential (or a running local daemon).
# AHEADLOOP_PROJECT (recommended) pins the project; a checkout whose
# aheadloop.json names another one is refused.
# Optional labels for systems aheadloop does not detect itself:
#   CI_REPOSITORY, CI_RUN_ID, CI_PULL_REQUEST, CI_HEAD_SHA
set -euo pipefail
args=(--timeout "${AHEADLOOP_TIMEOUT:-60m}" --report "${AHEADLOOP_REPORT:-aheadloop-report.json}")
[ -n "${CI_REPOSITORY:-}" ] && args+=(--repository "$CI_REPOSITORY")
[ -n "${CI_RUN_ID:-}" ] && args+=(--run-id "$CI_RUN_ID")
[ -n "${CI_PULL_REQUEST:-}" ] && args+=(--pull-request "$CI_PULL_REQUEST")
[ -n "${CI_HEAD_SHA:-}" ] && args+=(--head-sha "$CI_HEAD_SHA")
exec aheadloop ci verify "${args[@]}"
