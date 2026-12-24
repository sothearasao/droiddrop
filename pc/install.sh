#!/bin/sh
# Installs DroidDrop for this user. "./install.sh remove" takes it away again.
set -e
cd "$(dirname "$0")"
data=${XDG_DATA_HOME:-$HOME/.local/share} bin=$HOME/.local/bin
if [ "$1" = remove ]; then
  rm -f "$bin/droiddrop" "$data/applications/droiddrop.desktop" "$data/icons/hicolor/512x512/apps/droiddrop.png"
  echo "Removed. Settings are still in ~/.config/DroidDrop."
  exit
fi
mkdir -p "$bin" "$data/applications" "$data/icons/hicolor/512x512/apps"
install -m 755 droiddrop "$bin/droiddrop"
install -m 644 droiddrop.png "$data/icons/hicolor/512x512/apps/droiddrop.png"
sed "s|^Exec=droiddrop|Exec=\"$bin/droiddrop\"|" droiddrop.desktop > "$data/applications/droiddrop.desktop"
echo "Installed. Open DroidDrop from your applications, or run: $bin/droiddrop ui"
