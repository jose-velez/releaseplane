# ReleasePlane

ReleasePlane is the missing local-first release layer between coding agents and production.

It gives one machine a durable, multi-project control plane for agent review, deterministic validation, governed merge, deployment, and production proof. The first client is a native macOS menu-bar app; the engine and CLI are portable.

> Status: early implementation. The manifest and plugin contracts are not stable before v0.1.

## Principles

- Agents may review, diagnose, and propose repairs. Deterministic policy owns release authority.
- A release is not complete until the deployed revision and health contract are verified.
- Every run is reproducible and attributable from base SHA to production receipt.
- Project configuration is portable; credentials and machine-specific values remain local.
- Concurrent projects are isolated by worktree, process, container, and environment locks.

## Repository layout

- `cmd/releaseplane`: portable CLI and daemon entry point.
- `internal`: workflow engine, scheduler, storage, adapters, and local API.
- `apps/macos`: native SwiftUI menu-bar client.
- `schemas`: public manifest schemas.
- `examples`: safe fixture projects and manifests.
- `docs`: architecture, security model, and contributor documentation.

## Development

```bash
make test
make build
./bin/releaseplane daemon
```

The daemon listens only on loopback. Run `releaseplane doctor` to see its data directory, API address, and adapter availability.

## First project

```bash
releaseplane daemon
releaseplane init --from-github-actions /path/to/repository
# Review .releaseplane/project.yaml and import-report.json.
releaseplane project add /path/to/repository
releaseplane run validate --project your-project-id --wait
```

The Actions importer converts portable `run:` commands and reports hosted actions, matrices, service containers, expressions, and deployment jobs that require an explicit local equivalent.

Build the local macOS bundle with `scripts/build-macos-app.sh`. The bundle includes both the native menu app and portable daemon.

## License

Apache-2.0. See `LICENSE`.
