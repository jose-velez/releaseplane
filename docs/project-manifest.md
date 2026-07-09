# Project manifest

Each repository opts in with `.releaseplane/project.yaml`. Running commands requires explicit local approval of that file's SHA-256 digest; changing even a comment requires re-approval.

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
    - id: integration
      run: npm run test:integration
      runtime: docker
      image: node:24-alpine
deployments:
  production:
    adapter: ssh-systemd
    run: ./scripts/deploy-production.sh
    approval: policy
    verify:
      - id: revision
        run: ./scripts/verify-production.sh "$RELEASEPLANE_DEPLOY_SHA"
policy:
  autonomy: ship
  resourceWeight: 2
  requireCleanTree: true
```

## Runtimes

- `host` executes in the isolated worktree with a bounded shell and timeout.
- `docker` mounts the isolated worktree read/write at `/workspace`; `image` is required.
- `compose` allocates a run-specific Compose project; `composeService` is required.

Steps form a DAG through `needs`. Required failures block release authority. Optional failures remain visible but do not fail the pipeline unless a required step depends on them.

## Deployment variables

Deployment and verification commands receive:

- `RELEASEPLANE_RUN_ID`
- `RELEASEPLANE_ENVIRONMENT`
- `RELEASEPLANE_DEPLOY_SHA`
- `RELEASEPLANE_TESTED_TREE`

Secrets must be resolved locally by the command or a future Keychain adapter; do not commit them to this file.

