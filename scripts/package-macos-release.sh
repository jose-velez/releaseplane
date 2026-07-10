#!/bin/zsh
set -euo pipefail

ROOT="${0:A:h:h}"
GO_BINARY="${GO:-go}"
VERSION="${RELEASEPLANE_VERSION:-$(<"$ROOT/VERSION")}"
ARCH="$(uname -m)"
APP="$ROOT/dist/ReleasePlane.app"
NAME="ReleasePlane-$VERSION-macos-$ARCH"
STAGE="$ROOT/dist/$NAME"
ARCHIVE="$ROOT/dist/$NAME.zip"
CHECKSUM="$ARCHIVE.sha256"
MODULES_FILE="$(mktemp)"

cleanup() {
  rm -f "$MODULES_FILE"
}
trap cleanup EXIT

if [[ ! -d "$APP" ]]; then
  print -u2 "ReleasePlane.app is missing; run scripts/build-macos-app.sh first"
  exit 1
fi

codesign --verify --deep --strict "$APP"

rm -rf "$STAGE"
rm -f "$ARCHIVE" "$CHECKSUM"
mkdir -p "$STAGE/THIRD_PARTY_NOTICES"

ditto "$APP" "$STAGE/ReleasePlane.app"
cp "$ROOT/LICENSE" "$ROOT/NOTICE" "$ROOT/packaging/INSTALL.md" "$STAGE/"
print "Source: https://github.com/jose-velez/releaseplane/tree/v$VERSION" > "$STAGE/SOURCE.txt"

GOCACHE="${GOCACHE:-$ROOT/.build/go-cache}" \
GOMODCACHE="${GOMODCACHE:-$ROOT/.build/go-mod-cache}" \
  "$GO_BINARY" list -m -f '{{if not .Main}}{{.Path}}{{"\t"}}{{.Version}}{{"\t"}}{{.Dir}}{{end}}' all > "$MODULES_FILE"

while IFS=$'\t' read -r module moduleVersion moduleDirectory; do
  [[ -n "$module" && -d "$moduleDirectory" ]] || continue
  destination="$STAGE/THIRD_PARTY_NOTICES/${module//\//__}@$moduleVersion"
  mkdir -p "$destination"
  while IFS= read -r license; do
    relative="${license#$moduleDirectory/}"
    cp "$license" "$destination/${relative//\//__}"
  done < <(find "$moduleDirectory" -maxdepth 2 -type f \( -iname 'LICENSE*' -o -iname 'COPYING*' -o -iname 'NOTICE*' \) | sort)
done < "$MODULES_FILE"

ditto -c -k --sequesterRsrc --keepParent "$STAGE" "$ARCHIVE"
checksum="$(shasum -a 256 "$ARCHIVE" | cut -d ' ' -f 1)"
print "$checksum  ${ARCHIVE:t}" > "$CHECKSUM"
rm -rf "$STAGE"

print "$ARCHIVE"
print "$CHECKSUM"
