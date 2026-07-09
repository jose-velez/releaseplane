# ReleasePlane for macOS

The first ReleasePlane client is a native SwiftUI menu-bar app. It is a thin client: the local daemon owns project approval, policy, execution, and release state. The app can register a project with a native folder picker, launch Review/Validate/Ship runs, and resolve pending release approvals without opening a terminal.

Content Mode replaces project names, paths, branches, and environments with stable presentation-safe aliases in the UI. It never changes values sent to the daemon.

## Run

```bash
swift run ReleasePlaneMac
```

The client connects to `http://127.0.0.1:7443` by default. Override the endpoint or provide the daemon installation token with:

```bash
RELEASEPLANE_API_URL=http://127.0.0.1:7443 \
RELEASEPLANE_API_TOKEN=... \
swift run ReleasePlaneMac
```

When `RELEASEPLANE_API_TOKEN` is unset or empty, the app discovers the token in this order:

1. `$RELEASEPLANE_DATA_DIR/api-token`
2. `~/.releaseplane/api-token`

Whitespace around file-based and environment tokens is ignored.

Token files are read lazily for every request. A packaged app can therefore launch before the daemon creates `api-token`; its next polling request will automatically use the new token.

## Bundled daemon

A packaged `ReleasePlane.app` can include the `releaseplane` executable at:

```text
ReleasePlane.app/Contents/Resources/releaseplane
```

On launch, the app runs that exact bundled executable with the `daemon` argument and appends its output to `~/.releaseplane/daemon.log`. It does not install or search for a system-wide executable. If the resource is absent—as it is during ordinary SwiftPM builds and unit tests—the app does nothing. A bundled daemon that exits because another daemon already owns the local endpoint does not interrupt the menu-bar client.

## Test

```bash
swift test
```

Tests use an injected HTTP transport and do not require a running daemon.
