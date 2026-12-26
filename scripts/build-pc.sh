#!/bin/bash
# Builds the Windows and Linux apps into dist/. Needs only Go; runs on any system.
set -euo pipefail
cd "$(dirname "$0")/.."
VERSION=${1:-0.10.8}
B=$PWD/dist/pc
rm -rf "$B"; mkdir -p "$B"
# The icon and details that Windows shows for a program.
cp pc/winres.json "$B/"; cp pc/icon.png "$B/icon.png"
(cd engine/cmd/droiddrop && rm -f ./*.syso && go run github.com/tc-hib/go-winres@v0.3.3 make --in "$B/winres.json" --arch amd64,arm64 \
  --product-version "$VERSION.0" --file-version "$VERSION.0")
trap 'rm -f "$PWD"/engine/cmd/droiddrop/*.syso' EXIT
# Files in the archive belong to nobody here; GNU tar and the Mac's say so differently.
if tar --version | grep -q GNU; then ROOT=(--owner=0 --group=0 --numeric-owner); else ROOT=(--uid 0 --gid 0); fi
build() { # system, processor, output, more linker flags
  (cd engine && CGO_ENABLED=0 GOOS=$1 GOARCH=$2 go build -trimpath -ldflags "-s -w -X main.version=$VERSION $4" -o "$3" ./cmd/droiddrop)
}
for pair in amd64:x64 arm64:arm64; do
  go=${pair%:*} name=${pair#*:}
  w=$B/DroidDrop-windows-$name; mkdir "$w"
  build windows "$go" "$w/DroidDrop.exe" "-H windowsgui -X main.windowed=yes"
  build windows "$go" "$w/droiddrop-cli.exe" ""
  cp LICENSE "$w/LICENSE.txt"
  (cd "$w" && rm -f "../../DroidDrop-windows-$name.zip" && zip -qr "../../DroidDrop-windows-$name.zip" .)
  l=$B/DroidDrop-linux-$name; mkdir "$l"
  build linux "$go" "$l/droiddrop" ""
  cp LICENSE pc/install.sh pc/droiddrop.desktop "$l/"; cp pc/icon.png "$l/droiddrop.png"
  COPYFILE_DISABLE=1 tar "${ROOT[@]}" -C "$B" -czf "dist/DroidDrop-linux-$name.tar.gz" "DroidDrop-linux-$name"
done
ls -l dist/DroidDrop-{windows,linux}-*
