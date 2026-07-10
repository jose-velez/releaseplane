#!/bin/zsh
set -euo pipefail

ROOT="${0:A:h:h}"
GO_BINARY="${GO:-go}"
VERSION="${RELEASEPLANE_VERSION:-$(<"$ROOT/VERSION")}"
CONFIGURATION="${CONFIGURATION:-release}"
ARCH="$(uname -m)"
APP="$ROOT/dist/ReleasePlane.app"
BUILD_ROOT="${RELEASEPLANE_BUILD_ROOT:-$ROOT/.build}"
SWIFT_HOME="${SWIFT_HOME:-$BUILD_ROOT/swift-home}"
CLANG_CACHE="${CLANG_MODULE_CACHE_PATH:-$BUILD_ROOT/clang-cache}"

cd "$ROOT"
mkdir -p "$ROOT/bin" "$ROOT/dist" "$SWIFT_HOME" "$CLANG_CACHE"

GOCACHE="${GOCACHE:-$ROOT/.build/go-cache}" \
GOMODCACHE="${GOMODCACHE:-$ROOT/.build/go-mod-cache}" \
  "$GO_BINARY" build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$ROOT/bin/releaseplane" ./cmd/releaseplane

HOME="$SWIFT_HOME" \
CFFIXED_USER_HOME="$SWIFT_HOME" \
XDG_CACHE_HOME="$BUILD_ROOT/swift-cache" \
CLANG_MODULE_CACHE_PATH="$CLANG_CACHE" \
SWIFTPM_MODULECACHE_OVERRIDE="$CLANG_CACHE" \
  swift build --disable-sandbox --package-path "$ROOT/apps/macos" -c "$CONFIGURATION"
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
cp "$ROOT/packaging/ReleasePlane.icns" "$APP/Contents/Resources/ReleasePlane.icns"
cp "$ROOT/packaging/Info.plist" "$APP/Contents/Info.plist"
plutil -replace CFBundleGetInfoString -string "$VERSION" "$APP/Contents/Info.plist"
chmod 755 "$APP/Contents/MacOS/ReleasePlane" "$APP/Contents/Resources/releaseplane"

if command -v codesign >/dev/null; then
  identity="${CODESIGN_IDENTITY:--}"
  signingOptions=(--force --sign "$identity")
  if [[ "$identity" != "-" ]]; then
    signingOptions+=(--options runtime --timestamp)
  fi
  codesign "${signingOptions[@]}" "$APP/Contents/Resources/releaseplane"
  codesign "${signingOptions[@]}" "$APP/Contents/MacOS/ReleasePlane"
  codesign "${signingOptions[@]}" "$APP"
fi

print "$APP"
