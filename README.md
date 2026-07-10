# ReleasePlane

ReleasePlane is a local-first release control plane for the agentic era. It turns the work between “the code is done” and “production is verified” into one governed run:

```text
agent review -> repair loop -> isolated checks -> PR/status -> approval -> native merge -> deploy -> production proof
```

One daemon manages multiple repositories concurrently. The first client is a native macOS menu-bar app, and the same engine is available through a CLI, loopback API, and MCP server.

> Status: v0.1.0-beta.2. The v1 manifest is strict, but interfaces may still change before v0.1.0.

## What works today

- One-click Review, Validate, and Ship from a native Mac status-bar app.
- Multiple registered projects, weighted concurrency, per-project locks, and per-environment deployment locks.
- Immutable branch/manifest snapshots, detached Git worktrees, synthetic merge-tree testing, and exact lineage receipts.
- Structured Codex review plus a bounded repair-and-re-review loop. Review history is visible in every client, repaired commits are preserved on `releaseplane/repairs/<run-id>`, executable policy files are protected, and any Ship run containing an agent repair requires local approval.
- Host checks in a deny-by-default macOS sandbox; Docker checks are offline by default; repository-controlled Compose requires an explicit privileged opt-in.
- GitHub Actions import for portable commands and literal environments, with an honest parity report for hosted-only behavior.
- GitHub PR/status integration, branch-protection-compatible native PR merges, stale-base protection, and post-merge tested-tree verification.
- Command, SSH/systemd, Cloudflare Wrangler, HTTPS webhook, and DigitalOcean App Platform deployment adapters.
- Required revision, readiness, and smoke verification with append-only deployment receipts.
- Secrets from macOS Keychain or explicit environment references, redacted before logs and SQLite evidence are written.
- MCP tools that let coding agents inspect runs and propose work. Agent-originated Ship requests always stop at a local approval gate.
- Content Mode, which aliases project, branch, path, and environment details and hides raw diagnostics, findings, URLs, and commit evidence in the Mac UI for demos and videos.

## Trust model

Agents can review, diagnose, repair ordinary source files, and propose a release. They do not own release authority. The approved manifest, deterministic checks, policy, exact Git state, and local operator decide whether merge or deployment can happen.

Ship is supported for GitHub repositories in v0.1. ReleasePlane submits the reviewed head through GitHub's native pull-request merge path without an administrator bypass, so required reviews, checks, branch protection, and merge queues remain authoritative. Projects with `forge: local` support Review and Validate, but Ship stops before deployment because no authoritative merged ref exists.

ReleasePlane executes repository-defined commands. Add only repositories you trust, review imported manifests, and keep production secrets out of validation checks. See [the threat model](docs/threat-model.md) for the full boundary and current non-goals.

## Requirements

The packaged app targets macOS 14 or newer. Building from source currently uses:

- Go 1.26+
- Swift 6.2+
- Git

Optional integrations use locally authenticated CLIs: `codex`, `gh`, `docker`, `doctl`, and `wrangler`.

## Build and run

```bash
make check
make build
./bin/releaseplane daemon
```

In another terminal:

```bash
./bin/releaseplane doctor
./bin/releaseplane init --from-github-actions /path/to/repository
# Review .releaseplane/project.yaml and .releaseplane/import-report.json.
./bin/releaseplane project add /path/to/repository
./bin/releaseplane run validate --project your-project-id --wait
```

To keep ReleasePlane policy outside a target repository, register an operator-owned profile instead:

```bash
./bin/releaseplane project add \
  --profile /path/to/operator-profiles/my-service.yaml \
  /path/to/repository
```

External profiles support project-specific host tool paths plus narrowly scoped `trusted: true` post-deployment host verification such as SSH revision proof. Pre-merge checks remain sandboxed. Profiles stay digest-approved and Git-identity-bound, and must live outside the target repository.

Build the native app bundle:

```bash
make app
open dist/ReleasePlane.app
```

`make release` creates an Apple Silicon beta archive, a SHA-256 checksum, and complete bundled dependency notices. The current public beta is ad-hoc signed for local use and is not Apple-notarized; see the installation note in the archive. A Developer ID identity is required for a notarized public binary.

The app contains the daemon and starts it when needed. State, the loopback API token, worktrees, and redacted run evidence live under `~/.releaseplane` by default.

When a selected repository or external profile is under macOS-protected Desktop, Documents, Downloads, network, or removable storage, macOS asks for folder access once. This is an operating-system file-access grant, not a ReleasePlane release approval; Review, Validate, and Ship keep their normal policy behavior after it is granted.

## GitHub Actions onboarding

`releaseplane init --from-github-actions` converts portable `run:` commands and literal job/step environment values. Imported hosted commands keep explicit network access and are serialized because they share one local worktree. Checkout is already supplied by ReleasePlane.

The generated parity report calls out conditions, schedules, toolchain setup, matrices, services, artifacts, expressions, job dependencies, run defaults, custom shells/directories, permissions, concurrency, timeouts, continue-on-error behavior, parallel jobs, and deployments that need a local equivalent. It never labels those features as migrated when they are not.

## Project manifest

Each project uses either a repository-owned `.releaseplane/project.yaml` or an approved external local profile. A minimal Go project looks like:

```yaml
version: 1
project:
  id: example-service
  name: Example Service
  defaultBranch: main
  forge: github
pipeline:
  review:
    provider: codex
    maxRepairIterations: 2
  checks:
    - id: test
      run: go test -race ./...
    - id: vet
      run: go vet ./...
      needs: [test]
policy:
  autonomy: validate
  resourceWeight: 1
  requireCleanTree: true
```

See [the manifest reference](docs/project-manifest.md), [adapter examples](docs/adapters.md), and the [`examples`](examples) directory.

## Agent interface

With the daemon running, `releaseplane mcp serve` exposes tools to list projects/runs, inspect evidence, start Review or Validate, and propose Ship. Cancellation remains a local operator action in v0.1 and is intentionally not exposed to agents. The MCP process speaks over standard input/output and delegates its limited authority to the authenticated local daemon.

## Repository layout

- `cmd/releaseplane`: CLI, daemon, importer, and MCP entry point.
- `internal`: workflow engine, scheduler, storage, adapters, secrets, and local API.
- `apps/macos`: native SwiftUI menu-bar and dashboard client.
- `schemas`: public manifest schema.
- `examples`: portable starter manifests.
- `docs`: architecture, adapters, security, and project configuration.

## Contributing

Run `make check` before opening a pull request. Security-sensitive state-machine and adapter changes require focused tests. See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

Apache-2.0. See [LICENSE](LICENSE).
