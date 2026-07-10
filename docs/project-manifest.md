# Project manifest

Each repository opts in with `.releaseplane/project.yaml`. Running commands requires explicit local approval of that file's SHA-256 digest; changing even a comment requires re-approval.

`project.forge` accepts `github` and `local`. GitHub supports Review, Validate, and Ship through native pull-request governance. Local repositories support Review and Validate only in v0.1; Ship requires an authoritative remote merge commit and stops before deployment when `forge: local` is selected.

```yaml
version: 1
project:
  id: my-service
  name: My Service
  defaultBranch: main
  forge: github
pipeline:
  review:
    provider: codex
    maxRepairIterations: 3
  checks:
    - id: lint
      run: npm run lint
    - id: test
      run: npm test
      needs: [lint]
      env:
        CI: "true"
    - id: integration
      run: npm run test:integration
      runtime: docker
      image: node:24-alpine
deployments:
  production:
    adapter: ssh-systemd
    run: ./scripts/deploy-production.sh
    secrets:
      DIGITALOCEAN_ACCESS_TOKEN: keychain://digitalocean-production
    approval: policy
    verify:
      - id: revision
        run: ./scripts/verify-production.sh "$RELEASEPLANE_DEPLOY_SHA"
        network: true
        proof: revision
policy:
  autonomy: ship
  resourceWeight: 2
  requireCleanTree: true
```

## Runtimes

- `host` executes inside a macOS sandbox with an isolated temporary home, bounded shell, and timeout.
- `docker` mounts only the isolated worktree at `/workspace`; `image` is required. It uses `--network none --pull never` unless the step declares `network: true`.
- `compose` allocates a run-specific Compose project; `composeService` is required. Because repository-controlled Compose files can mount arbitrary host paths, it also requires `policy.allowPrivilegedContainers: true`.

Steps form a DAG through `needs`. Required failures block release authority. Optional failures remain visible but do not fail the pipeline unless a required step depends on them.

`policy.resourceWeight` accepts 1 through 8 weighted execution units. The daemon's default capacity is 8, so every valid project can run without extra flags; reduce `--capacity` only when intentionally constraining local resource use.

`env` adds literal, non-secret values to one step. Environment and secret binding names use uppercase letters, digits, and underscores. `RELEASEPLANE_*` and authority-bearing process/toolchain variables such as `PATH`, `HOME`, `TMPDIR`, Git/SSH/Docker configuration, and language cache locations are reserved; manifest input cannot turn those values into sandbox permissions. Use `secrets` for credentials instead of committing them as `env` values.

Host and Docker steps are offline by default. Set `network: true` only on steps that need external access. Host language caches are private to each step rather than mounted from the user's account, so Go checks need `network: true` when required modules are not vendored. Every deployment must declare a non-empty verification DAG with at least one `proof: revision` step that compares target-reported state to `RELEASEPLANE_DEPLOY_SHA`. Every revision-proof step must be required, and ReleasePlane records a verified deployment only when a revision-proof step actually succeeds. Other probes may declare `proof: readiness` or `proof: smoke`.

## Deployment variables

Deployment and verification commands receive:

- `RELEASEPLANE_RUN_ID`
- `RELEASEPLANE_ENVIRONMENT`
- `RELEASEPLANE_DEPLOYMENT_ID`
- `RELEASEPLANE_DEPLOY_SHA`
- `RELEASEPLANE_TESTED_TREE`

Secrets are explicit deployment or verification environment bindings. Supported references are `keychain://name` and `env://NAME`; values are resolved only for that step and are redacted before logs or SQLite evidence are written. Pipeline checks cannot receive deployment secrets.

```bash
security add-generic-password -U -a "$USER" \
  -s dev.releaseplane.secret.digitalocean-production -w
```

Do not put secret values in the manifest. Normal validation steps receive an isolated temporary `HOME` and do not inherit SSH-agent, Docker, or arbitrary process environment credentials. Deployment steps are the privileged boundary and receive only their declared secrets plus the credentials needed by their selected local deployment tool.
