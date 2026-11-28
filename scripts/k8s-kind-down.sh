#!/usr/bin/env bash
# Deletes the local kind cluster of the Kubernetes demos and its demo state.
set -euo pipefail
NAME="${AL_KIND_CLUSTER:-aheadloop-dev}"
kind delete cluster --name "$NAME"
rm -rf "/tmp/al-k8s-$NAME"
