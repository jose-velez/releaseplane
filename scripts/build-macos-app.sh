#!/bin/zsh
set -euo pipefail

ROOT="${0:A:h:h}"
GO_BINARY="${GO:-go}"
CONFIGURATION="${CONFIGURATION:-release}"
ARCH="$(uname -m)"
APP="$ROOT/dist/ReleasePlane.app"

cd "$ROOT"
mkdir -p "$ROOT/bin" "$ROOT/dist"

GOCACHE="${GOCACHE:-$ROOT/.build/go-cache}" \
GOMODCACHE="${GOMODCACHE:-$ROOT/.build/go-mod-cache}" \
  "$GO_BINARY" build -trimpath -ldflags "-s -w" -o "$ROOT/bin/releaseplane" ./cmd/releaseplane

swift build --package-path "$ROOT/apps/macos" -c "$CONFIGURATION"
SWIFT_BINARY="$ROOT/apps/macos/.build/$ARCH-apple-macosx/$CONFIGURATION/ReleasePlaneMac"
if [[ ! -x "$SWIFT_BINARY" ]]; then
  SWIFT_BINARY="$ROOT/apps/macos/.build/$CONFIGURATION/ReleasePlaneMac"
fi
if [[ ! -x "$SWIFT_BINARY" ]]; then
  print -u2 "Swift binary not found after build"
  exit 1
fi

rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Resources"
cp "$SWIFT_BINARY" "$APP/Contents/MacOS/ReleasePlane"
cp "$ROOT/bin/releaseplane" "$APP/Contents/Resources/releaseplane"
cp "$ROOT/packaging/Info.plist" "$APP/Contents/Info.plist"
chmod 755 "$APP/Contents/MacOS/ReleasePlane" "$APP/Contents/Resources/releaseplane"

if command -v codesign >/dev/null; then
  codesign --force --deep --sign "${CODESIGN_IDENTITY:--}" "$APP"
fi

print "$APP"

