# Built-in adapters

## GitHub

The GitHub adapter uses the authenticated `gh` CLI. A Ship run fetches the current remote base, reviews the feature head, tests a synthetic merge tree, pushes the exact reviewed head, and creates or updates its pull request. It publishes `ReleasePlane/validated` before asking for local approval, whose evidence includes the base, head, tested tree, and pull-request URL.

After approval, ReleasePlane revalidates the immutable project identity and remote base, then calls GitHub's native `gh pr merge --merge --match-head-commit` path. It never passes `--admin`; required reviews, checks, branch protection, and merge queues remain authoritative. ReleasePlane waits for GitHub's reported merge commit, fetches the protected branch, requires that commit to be its tip, and requires its tree to equal the locally tested tree before deployment. If GitHub or a merge queue produces a different tree, the PR may already be merged, but ReleasePlane fails the run and does not deploy it.

GitHub is the only forge that supports Ship in v0.1. `forge: local` supports Review and Validate only; Ship stops before any deployment rather than deploying an unreferenced synthetic commit.

## DigitalOcean Droplets and ordinary servers

Use `ssh-systemd` with a checked-in deployment script. The script can upload an artifact or connect over SSH, run migrations, restart systemd or Docker Compose, and return only after readiness succeeds. ReleasePlane then runs the independent `verify` DAG with the expected deployment SHA available in the environment.

```yaml
deployments:
  production:
    adapter: ssh-systemd
    run: ./scripts/deploy-droplet.sh "$RELEASEPLANE_DEPLOY_SHA"
    approval: policy
    verify:
      - id: ready
        run: curl --fail --silent --show-error https://service.example/health/ready
        network: true
        proof: readiness
      - id: revision
        run: test "$(curl --fail --silent https://service.example/version)" = "$RELEASEPLANE_DEPLOY_SHA"
        needs: [ready]
        network: true
        proof: revision
```

DigitalOcean App Platform has a dedicated adapter:

```yaml
deployments:
  production:
    adapter: digitalocean-app
    appId: 12345678-1234-1234-1234-123456789abc
    forceRebuild: false
    secrets:
      DIGITALOCEAN_ACCESS_TOKEN: keychain://digitalocean-production
    verify:
      - id: revision
        run: test "$(curl --fail --silent https://service.example/version)" = "$RELEASEPLANE_DEPLOY_SHA"
        network: true
        proof: revision
```

The adapter runs `doctl apps create-deployment <app-id> --wait --output json`; `forceRebuild: true` adds the corresponding `--force-rebuild` flag. ReleasePlane parses the returned deployment, requires its component evidence to include the intended `source_commit_hash`, and records the provider deployment ID/source revisions in the terminal receipt. The independent revision-proof verification step is still required.

Bind `DIGITALOCEAN_ACCESS_TOKEN` through a Keychain reference when `doctl` is not already authenticated; ReleasePlane injects it only into the deployment process and redacts its value from evidence.

## Cloudflare Workers

Use `cloudflare-wrangler` with a repository script that calls Wrangler and returns the deployed version. Add HTTP or command verification rather than treating a successful upload as production proof.

## Generic targets

- `command` covers any local CLI, SSH script, deployment SDK, or infrastructure tool.
- `webhook` requires HTTPS, refuses redirects, and sends the run ID, environment, deployment/idempotency ID, deployment SHA, and tested tree as JSON. The same deployment ID is sent in `Idempotency-Key` and `X-ReleasePlane-Deployment-ID`; only a direct 2xx response succeeds. Bind a `WEBHOOK_TOKEN` secret to add a bearer authorization header.

Adapters never waive review or required checks. Environment locks prevent simultaneous mutation of the same target.
