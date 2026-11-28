#!/usr/bin/env bash
# Creates the local three-node kind cluster used by the Kubernetes demos (one
# control plane, two workers) on the local Docker engine. Disposable:
# scripts/k8s-kind-down.sh removes it.
set -euo pipefail
NAME="${AL_KIND_CLUSTER:-aheadloop-dev}"
if kind get clusters 2>/dev/null | grep -qx "$NAME"; then echo "kind cluster $NAME exists"; exit 0; fi
cfg=$(mktemp)
cat >"$cfg" <<YAML
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
name: $NAME
nodes:
- role: control-plane
- role: worker
- role: worker
YAML
kind create cluster --config "$cfg" --wait 300s
rm -f "$cfg"
