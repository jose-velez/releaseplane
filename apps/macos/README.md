# ReleasePlane for macOS

The first ReleasePlane client is a native SwiftUI menu-bar app. It is a thin client: the local daemon owns project approval, policy, execution, and release state. The app can register a project with a native folder picker, launch Review/Validate/Ship runs, and resolve pending release approvals without opening a terminal. Completed dashboard runs show compact provenance and production proof, including the tested tree, artifact digest, deployed SHA, target environment, and actual verification result.

Review and Validate use the repository's current checkout. Ship also uses the current checkout and selects no environment when none are configured, automatically uses a project's sole environment, or shows a target menu when multiple environments are available. The dashboard displays concise error and output excerpts for failed or interrupted steps.

Content Mode replaces project names, paths, branches, environments, and step names with stable presentation-safe aliases, and hides raw diagnostics, review details, pull-request URLs, and commit evidence in the UI. It never changes values sent to the daemon and is not an API/log/export sanitizer; review recordings before publishing them.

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

The packaged bundle declares its need to read user-selected repositories and external profiles in macOS-protected Desktop, Documents, Downloads, network, and removable locations. macOS may show a one-time folder-access prompt the first time Git follows worktree metadata into one of those locations. Without that operating-system grant, the bundled daemon cannot inspect or release that repository.

The packaged app adds the standard Apple Silicon Homebrew, Intel Homebrew, and system binary directories to the daemon's inherited `PATH`. Set `RELEASEPLANE_TOOL_PATH` to a colon-separated list of additional absolute tool directories when using a version manager or nonstandard installation.

## Test

```bash
swift test --disable-sandbox
```

Tests use an injected HTTP transport and do not require a running daemon.

The source build is ad-hoc signed for local testing. Public binary distribution additionally requires an Apple Developer ID signature and notarization.
