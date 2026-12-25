#!/bin/bash
# Builds dist/DroidDrop.app for Apple silicon and Intel, and a zip of it.
# Needs Go and the Xcode Command Line Tools.
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION=${1:-0.10.5}
APP=dist/DroidDrop.app
B=mac/.build
rm -rf "$APP" "dist/DroidDrop-mac-$VERSION.zip"
mkdir -p "$APP/Contents/"{MacOS,Helpers,Resources} "$B"
APPS=() ENGINES=()
for pair in arm64:arm64 x86_64:amd64; do
  arch=${pair%:*}
  (cd engine && CGO_ENABLED=0 GOOS=darwin GOARCH=${pair#*:} go build -trimpath \
    -ldflags "-s -w -X main.version=$VERSION" -o "../$B/engine-$arch" ./cmd/droiddrop)
  BUILD=(swift build -c release --package-path mac --triple "$arch-apple-macosx13.0" --scratch-path "$B/$arch")
  "${BUILD[@]}"
  ENGINES+=("$B/engine-$arch")
  APPS+=("$("${BUILD[@]}" --show-bin-path)/DroidDrop")
done
lipo -create "${ENGINES[@]}" -output "$APP/Contents/Helpers/droiddrop"
lipo -create "${APPS[@]}" -output "$APP/Contents/MacOS/DroidDrop"
strip -S -x "$APP/Contents/MacOS/DroidDrop" # debug data names folders on this computer
if grep -qa "$HOME" -r "$APP"; then echo "error: the app names a folder of yours" >&2; exit 1; fi
sed "s/__VERSION__/$VERSION/" mac/Info.plist > "$APP/Contents/Info.plist"
swift mac/icon.swift "$B/AppIcon.iconset"
iconutil -c icns "$B/AppIcon.iconset" -o "$APP/Contents/Resources/AppIcon.icns"
# Ad-hoc signature. Set CODESIGN_IDENTITY to use a Developer ID.
codesign --force --options runtime -s "${CODESIGN_IDENTITY:--}" "$APP/Contents/Helpers/droiddrop"
codesign --force --options runtime -s "${CODESIGN_IDENTITY:--}" "$APP"
codesign --verify --strict "$APP"
ditto -c -k --keepParent "$APP" "dist/DroidDrop-mac-$VERSION.zip"
echo "Built $APP"
