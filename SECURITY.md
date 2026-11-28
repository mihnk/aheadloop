# Security policy

## Supported versions

Aheadloop is pre-release. There are no published releases and no supported versions yet.
Reports are evaluated against the current state of the default branch.

## Reporting a vulnerability

Report vulnerabilities privately using GitHub private vulnerability reporting for this
repository (the "Report a vulnerability" button on the Security tab). Do not open a public issue,
pull request or discussion for a suspected vulnerability.

Please include:

- the affected component (CLI, daemon, central server, worker, Kubernetes executor or Helm chart,
  web console, agent integration) and the commit you tested;
- the mode (standalone, remote server, Kubernetes) and relevant configuration, with secrets
  removed;
- steps to reproduce, and what an attacker needs (local user, agent in a workspace, network
  access, a credential of which role);
- the impact you observed, for example a gate that passes without applicable evidence, access to
  another project's content, or a privilege escalation from a check container.

Never include real credentials, private keys or client bundles.

## Scope

The security model, its trust boundaries and what is and is not claimed are described in
[docs/security.md](docs/security.md). In particular:

- **Hostile multi-tenant isolation is not claimed.** Containers and Pods share a kernel; teams,
  pools and quotas are governance within one trusted organization.
- Standalone mode trusts the local OS user. Actions available to any process of that user
  (including an agent approving a policy) are documented limitations, not vulnerabilities.
- Workers and the central server are trusted infrastructure.

Issues that break a documented guarantee are in scope, for example: a gate accepting evidence that
does not apply to the evaluated snapshot, result reuse of an ineligible check, an unauthenticated or
under-authorized server endpoint, cross-project content access, a browser API that performs
actions, or an execution Pod that obtains the Pod Secret or Kubernetes API access.
