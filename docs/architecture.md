# Architecture

ReleasePlane is a local control plane with three independently testable layers:

1. `releaseplane` is a portable CLI and background daemon. The daemon owns project registration, scheduling, durable state, policy, execution, and adapter lifecycles.
2. The local HTTP API exposes versioned JSON resources and a server-sent event stream. Clients never write the database directly.
3. ReleasePlane for macOS is a SwiftUI client. It contains presentation state but no release authority.

## Release invariant

A successful production receipt must connect:

```text
base SHA -> head SHA -> tested tree SHA -> artifact digest -> merge SHA -> deployed SHA -> verification evidence
```

Changing the source tree, manifest digest, base branch, or required policy invalidates downstream evidence.

For GitHub Ship runs, the tested head is published to a pull request before local approval. After approval, ReleasePlane revalidates repository identity and base state, delegates merge authority to GitHub's native protected-branch path, then fetches the reported merge commit and gates deployment on exact tested-tree equality. The local forge has no authoritative merged-ref mechanism and therefore supports Review and Validate only in v0.1.

In v0.1, `artifact digest` is recorded as `source-tree:<git-tree-sha>`: it proves the exact source input tested and deployed by source-based adapters. Adapters that upload a separate binary or archive should additionally report that artifact's content digest in their deployment output; a first-class binary-artifact contract is planned for a later schema version.

The approved manifest and selected head SHA are snapshotted into the queued run together with the canonical repository path, a credential-safe origin fingerprint, forge, manifest version, and project-registration version. External local profiles additionally freeze their digest-approved raw YAML and canonical path. ReleasePlane rechecks repository identity when scheduled work begins and again immediately before merge or deployment. Checks execute on a synthetic merge checkout; any tracked or untracked mutation invalidates evidence. Host checks are sandboxed and offline by default. Approved external-profile tool paths are project-specific and become read-only sandbox authority; repository revisions cannot redirect them. Docker checks use no network unless explicitly declared. Deployment receives a separate fresh checkout plus an append-only started receipt and idempotency key before remote mutation begins. A terminal success receipt requires the verification DAG and an explicit revision-proof step to succeed.

## Adapter boundary

The v0.1 built-in integrations are internal Go implementations behind narrow interfaces:

- Agent: structured review and bounded repair.
- Forge: repository metadata, pull requests, statuses, and merge.
- Executor: host, container, or remote deterministic steps.
- Deploy: environment mutation and deployment receipt.
- Verify: revision, readiness, smoke, and operational probes.

An out-of-process, versioned adapter protocol is a future extension point; v0.1 does not load third-party JSON-RPC plugins. Credentials are resolved only for the selected built-in deployment or verification boundary.

## Local API

The daemon binds to `127.0.0.1` and requires a random installation bearer token. Initial resources are:

- `GET /v1/health`
- `GET|POST /v1/projects`
- `GET|POST /v1/runs`
- `GET /v1/runs/{id}`
- `POST /v1/runs/{id}/cancel`
- `GET /v1/events`

The CLI and Mac app use the same API.
