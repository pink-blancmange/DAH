#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_DIR="$HOME/.local/bin"
APP_DIR="$HOME/.local/share/applications"
ICON_DIR="$HOME/.local/share/icons/hicolor/scalable/apps"
UNIT_DIR="$HOME/.config/systemd/user"

mkdir -p "$BIN_DIR" "$APP_DIR" "$ICON_DIR" "$UNIT_DIR"

if ! command -v go >/dev/null 2>&1; then
  echo "Go not found. Installing golang-go via apt..."
  sudo apt-get update && sudo apt-get install -y golang-go
fi

# Ensure FUSE 2 runtime library is present for Type 2 AppImages (without replacing fuse3)
if ! dpkg -s libfuse2t64 >/dev/null 2>&1 && ! dpkg -s libfuse2 >/dev/null 2>&1; then
  echo "Installing FUSE 2 runtime library for AppImage support..."
  sudo apt-get update
  sudo apt-get install -y libfuse2t64 2>/dev/null || sudo apt-get install -y libfuse2
fi

if ! command -v unsquashfs >/dev/null 2>&1; then
  echo "Installing squashfs-tools for AppImage icon and metadata extraction..."
  sudo apt-get update
  sudo apt-get install -y squashfs-tools
fi

echo "Building DAH..."
(cd "$REPO_DIR" && go build -o "$BIN_DIR/dah" .)

if [ -f "$REPO_DIR/dah.svg" ]; then
  cp "$REPO_DIR/dah.svg" "$ICON_DIR/dah.svg"
fi

cat > "$APP_DIR/dah.desktop" << DESKTOP
[Desktop Entry]
Version=1.0
Type=Application
Name=Debian App Hub
GenericName=Package Manager
Comment=Manage APT, Custom Repos, Flatpak, Snap, and AppImages
Exec=sh -c 'systemctl --user start dah.service >/dev/null 2>&1 || true; for i in $(seq 1 25); do curl -fs http://127.0.0.1:8750 >/dev/null 2>&1 && break; sleep 0.2; done; xdg-open http://127.0.0.1:8750'
Icon=dah
Terminal=false
Categories=System;PackageManager;Settings;
Keywords=apt;flatpak;snap;appimage;updates;packages;dah;
StartupNotify=false
DESKTOP

cat > "$UNIT_DIR/dah.service" << SERVICE
[Unit]
Description=DAH — Debian App Hub (Local Web UI)
After=network.target

[Service]
Type=simple
ExecStart=$BIN_DIR/dah
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
SERVICE

systemctl --user daemon-reload
systemctl --user enable --now dah.service
update-desktop-database "$APP_DIR" 2>/dev/null || true
gtk-update-icon-cache -f -t "$HOME/.local/share/icons/hicolor" 2>/dev/null || true

if [ ! -f /etc/sudoers.d/dah ]; then
  echo ""
  read -r -p "Configure passwordless sudo in /etc/sudoers.d/dah for package operations? [y/N] " reply
  if [[ "$reply" =~ ^[Yy]$ ]]; then
    echo "$USER ALL=(root) NOPASSWD: /usr/bin/apt-get, /usr/bin/apt-mark, /usr/bin/snap, /usr/sbin/dkms" | sudo tee /etc/sudoers.d/dah >/dev/null
    sudo chmod 0440 /etc/sudoers.d/dah
    echo "Configured /etc/sudoers.d/dah."
  fi
fi

echo ""
echo "Installed DAH to $BIN_DIR/dah and started dah.service on http://127.0.0.1:8750"
