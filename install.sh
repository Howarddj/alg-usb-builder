#!/bin/sh
# Adds ALG USB Builder to your app menu (for your user only; no root needed).
set -e
here=$(cd "$(dirname "$0")" && pwd)
mkdir -p "$HOME/.local/bin" "$HOME/.local/share/applications" "$HOME/.local/share/icons/hicolor/scalable/apps"
install -m 755 "$here/alg-usb-builder" "$HOME/.local/bin/alg-usb-builder"
install -m 644 "$here/alg-usb-builder.svg" "$HOME/.local/share/icons/hicolor/scalable/apps/alg-usb-builder.svg"
cat > "$HOME/.local/share/applications/alg-usb-builder.desktop" <<DESKTOP
[Desktop Entry]
Type=Application
Name=ALG USB Builder
Comment=Make a bootable USB stick for Arch Linux or Arch Linux GUI
Exec=$HOME/.local/bin/alg-usb-builder
Icon=alg-usb-builder
Terminal=false
Categories=System;Utility;
DESKTOP
update-desktop-database "$HOME/.local/share/applications" 2>/dev/null || true
echo "Installed. Open 'ALG USB Builder' from your app menu, or run: alg-usb-builder"
