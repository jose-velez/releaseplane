# Threat Model

ReleasePlane assumes the local operator and operating system account are trusted. Repository content, agent output, external adapters, network responses, and deployment targets are not trusted by default.

## Protected assets

- Source code and uncommitted work.
- Forge, agent, signing, server, and deployment credentials.
- Merge and production-deployment authority.
- Run evidence and provenance.

## Required controls

- Secrets are referenced by name, resolved at execution time, redacted from output, and never persisted in manifests or run evidence.
- A repository manifest cannot execute until its content digest is approved locally.
- Forks and untrusted revisions receive no secrets or mutating adapters.
- Agent output is schema-validated and treated as advisory input.
- Merge and deployment require deterministic evidence and policy authorization.
- Every environment has a mutual-exclusion lock and idempotency key.
- The daemon binds to loopback and authenticates every mutating request.
- Subprocesses receive explicit working directories, environment allowlists, timeouts, cancellation, and process-group cleanup.
- Content Mode redacts stable identifiers, domains, paths, and configured sensitive patterns before export.

## Explicit non-goals for v0.1

- Safely executing arbitrary public pull requests with production credentials.
- Multi-tenant use across untrusted operating-system users.
- Treating an LLM decision as sufficient authorization for merge, deployment, or rollback.

