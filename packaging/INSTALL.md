# ReleasePlane beta installation

This archive contains the Apple Silicon build of ReleasePlane 0.1.0-beta.1 for macOS 14 or newer.

The beta is ad-hoc signed for local use and is not Apple-notarized. Verify the accompanying SHA-256 checksum before opening it. macOS may require the standard Finder **Open** confirmation for an unnotarized application. If your security policy does not allow that, build the app from the tagged source instead.

Move `ReleasePlane.app` to `Applications`, launch it, then use **Add Project** from the menu-bar app. ReleasePlane stores its local database, API token, worktrees, and redacted evidence under `~/.releaseplane` by default.

The bundled daemon uses locally installed and authenticated tools such as `git`, `codex`, `gh`, `doctl`, `docker`, and `wrangler`. Only the tools required by a project's manifest need to be installed.
