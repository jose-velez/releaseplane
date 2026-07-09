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

## Adapter boundary

Built-in adapters conform to the same contracts planned for external process plugins:

- Agent: structured review, repair, and failure diagnosis.
- Forge: repository metadata, pull requests, statuses, and merge.
- Executor: host, container, or remote deterministic steps.
- Deploy: environment mutation and deployment receipt.
- Verify: revision, readiness, smoke, and operational probes.

External adapters communicate through versioned JSON-RPC over standard input and output. Credentials are passed by short-lived references or process environment only when policy authorizes the adapter.

## Local API

The daemon binds to `127.0.0.1` and requires a random installation bearer token. Initial resources are:

- `GET /v1/health`
- `GET|POST /v1/projects`
- `GET|POST /v1/runs`
- `GET /v1/runs/{id}`
- `POST /v1/runs/{id}/cancel`
- `GET /v1/events`

The CLI and Mac app use the same API.

