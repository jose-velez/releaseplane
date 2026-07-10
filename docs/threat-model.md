# Threat Model

ReleasePlane assumes the local operator and operating system account are trusted. Repository content, agent output, external adapters, network responses, and deployment targets are not trusted by default.

## Protected assets

- Source code and uncommitted work.
- Forge, agent, signing, server, and deployment credentials.
- Merge and production-deployment authority.
- Run evidence and provenance.

## Required controls

- Secrets are referenced by name, resolved at execution time, redacted from output, and never persisted in manifests or run evidence.
- Ordinary host checks run in a deny-by-default macOS sandbox with an isolated temporary home and language caches, no network unless declared, and no ambient SSH-agent, Docker, Keychain, Git repository metadata, or arbitrary environment credentials. The detached worktree's `.git` control path is write-protected. Docker checks receive Docker client access only for the fixed wrapper invocation and use an offline container by default. Deployment adapters are the explicit privileged boundary.
- Pipeline checks cannot receive secret bindings. Secrets are allowed only at deployment and verification boundaries.
- Repository-controlled Compose files are disabled unless `policy.allowPrivilegedContainers` explicitly accepts their host-mount authority.
- A repository manifest cannot execute until its content digest is approved locally.
- An external local profile must resolve to a regular file outside the repository. Its canonical path, digest, repository path, and Git-origin identity are bound into registration and run evidence. Its raw approved bytes are frozen for queued runs.
- Only an approved external local profile can declare a trusted post-deployment verification host step. Pre-merge checks always remain sandboxed. Trusted verification deliberately crosses the ordinary host sandbox boundary but inherits a fixed credential/tool allowlist rather than the daemon's full environment.
- Project-specific host tool paths can come only from an approved external profile, must resolve outside the repository, and are included in the sandbox read boundary. Repository revisions cannot redirect `PATH`.
- Forks and untrusted revisions receive no secrets or mutating adapters.
- Agent output is schema-validated and treated as advisory input.
- Agent repair attempts cannot modify ReleasePlane/GitHub policy, dependency manifests and lockfiles, common build/test configuration, container definitions, or repository scripts. Detached repair commits are preserved on a local `releaseplane/repairs/<run-id>` branch; a Ship run containing repairs always requires local approval.
- Merge and deployment require deterministic evidence and policy authorization.
- Every environment has a mutual-exclusion lock and idempotency key.
- The daemon binds to loopback and authenticates every mutating request.
- Subprocesses receive explicit working directories, environment allowlists, timeouts, cancellation, and process-group cleanup.
- Content Mode is a presentation feature, not a security boundary. In the Mac UI it aliases project/path/branch/environment values and hides raw step names, diagnostics, review details, commit evidence, and pull-request URLs. It does not rewrite the API, SQLite evidence, logs, terminal output, screenshots taken outside the app, or exported files.

## Explicit non-goals for v0.1

- Safely executing arbitrary public pull requests with production credentials.
- Multi-tenant use across untrusted operating-system users.
- Treating an LLM decision as sufficient authorization for merge, deployment, or rollback.
- Treating Content Mode as a substitute for reviewing a recording before publication.
- Proving the bytes of an external binary artifact when a v0.1 adapter deploys directly from a tested source tree; the receipt labels this evidence `source-tree:` rather than claiming a binary digest.

## GitHub native merge and exact-tree gate

ReleasePlane never writes the protected GitHub base ref directly. It creates or updates a pull request, publishes validation evidence on the exact reviewed head, rechecks the base after local approval, and invokes GitHub's native merge path with `--match-head-commit` and without `--admin`. GitHub branch protection, required reviews/checks, and merge queues therefore retain merge authority.

After GitHub reports the merge commit, ReleasePlane fetches the protected branch and requires both that commit at its tip and a tree equal to the locally tested synthetic merge tree before deployment. A merge queue or concurrent change can produce a different tree after submission; in that case the pull request may already be merged, but ReleasePlane records a failed run and withholds deployment. `forge: local` cannot establish this authoritative merged-ref lineage, so it supports Review and Validate but not Ship in v0.1.
