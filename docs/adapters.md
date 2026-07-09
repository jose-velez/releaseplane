# Built-in adapters

## GitHub

The GitHub adapter uses the authenticated `gh` CLI. A Ship run fetches the current remote base, reviews the feature head, tests a synthetic merge tree, pushes the exact reviewed head, creates or reuses its pull request, publishes `ReleasePlane/validated`, confirms the base has not moved, merges, fetches the authoritative merge commit, and requires its tree to equal the tested tree.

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
      - id: revision
        run: test "$(curl --fail --silent https://service.example/version)" = "$RELEASEPLANE_DEPLOY_SHA"
        needs: [ready]
```

DigitalOcean App Platform can use `adapter: command` with `doctl apps create-deployment` until its dedicated API adapter lands.

## Cloudflare Workers

Use `cloudflare-wrangler` with a repository script that calls Wrangler and returns the deployed version. Add HTTP or command verification rather than treating a successful upload as production proof.

## Generic targets

- `command` covers any local CLI, SSH script, deployment SDK, or infrastructure tool.
- `webhook` sends the run ID, deployment SHA, and tested tree as JSON and requires a 2xx response.

Adapters never waive review or required checks. Environment locks prevent simultaneous mutation of the same target.

