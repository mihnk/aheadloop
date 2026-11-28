# ADR-0008: A narrow Kubernetes client instead of client-go

Status: implemented (`internal/kube`).

## Context

The Kubernetes executor needs a handful of calls on Jobs, Pods, Secrets and logs, with watch.
The same binary is the standalone CLI.

## Options

1. `k8s.io/client-go`: complete, but adds the Kubernetes API machinery as dozens of transitive
   modules and grows the binary for every user.
2. A narrow standard-library client: typed subsets of Job, Pod and Secret, list, watch with
   resource versions, logs, rate limiting, bounded responses, in-cluster service-account
   authentication.

## Decision

Option 2. Only `internal/executor/kube` uses `internal/kube`. It has no kubeconfig support, no
discovery and no other resources.

## Consequences

- Replacement cost is one package if requirements grow.
- Growing it into a general client, or adding client-go, needs a new decision with a dependency
  justification.
