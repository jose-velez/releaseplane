# Changelog

## 0.1.0-beta.2 - 2026-07-10

- Operator-owned external project profiles with canonical path, Git-origin, digest, and frozen queued-run binding.
- Project-specific approved host tool paths without daemon-wide runtime pinning.
- Trusted host authority restricted to post-deployment verification; pre-merge checks remain sandboxed.
- Configurable deployment timeouts and detached Codex worktree support.
- Native external-profile registration, policy-source visibility, and Node/runtime-safe MTAA mapping.
- macOS protected-folder usage declarations so bundled Git operations can request one-time access instead of silently timing out.

## 0.1.0-beta.1 - 2026-07-09

Initial public beta candidate.

- Local multi-project release daemon, CLI, API, and MCP server.
- Native macOS menu-bar app with project/target selection, approvals, evidence, diagnostics, and Content Mode.
- Structured Codex review history, bounded repair loop, preserved repair branches, and mandatory approval after agent changes.
- Sandboxed host validation, container runtimes, honest GitHub Actions parity import, GitHub-native protected-branch merge with an exact-tree deployment gate, deployment adapters, and production verification.
- Exclusive daemon ownership, graceful worker shutdown, queued-run recovery, and append-only receipts with explicit interrupted/unknown deployment outcomes.
