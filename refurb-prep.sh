#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_DIR="$HOME/.local/bin"
APP_DIR="$HOME/.local/share/applications"
DESKTOP_DIR="${XDG_DESKTOP_DIR:-$HOME/Desktop}"
ICON_DIR="$HOME/.local/share/icons/hicolor/scalable/apps"
UNIT_DIR="$HOME/.config/systemd/user"

echo "=== DAH Refurb Edition Setup (Mac & PC Universal Safeguard) ==="

mkdir -p "$BIN_DIR" "$APP_DIR" "$ICON_DIR" "$UNIT_DIR"

# 1. Install build & runtime essentials + current kernel headers for DKMS
sudo apt-get update
sudo apt-get install -y dkms squashfs-tools "linux-headers-$(uname -r)" 2>/dev/null || true
sudo apt-get install -y libfuse2t64 2>/dev/null || sudo apt-get install -y libfuse2 2>/dev/null || true

if ! command -v go >/dev/null 2>&1; then
  sudo apt-get install -y golang-go
fi

# 2. Configure GRUB to always remember the last working kernel as fallback
if [ -f /etc/default/grub ]; then
  if grep -q '^GRUB_DEFAULT=' /etc/default/grub; then
    sudo sed -i 's/^GRUB_DEFAULT=.*/GRUB_DEFAULT=saved/' /etc/default/grub
  else
    echo 'GRUB_DEFAULT=saved' | sudo tee -a /etc/default/grub >/dev/null
  fi
  if grep -q '^GRUB_SAVEDEFAULT=' /etc/default/grub; then
    sudo sed -i 's/^GRUB_SAVEDEFAULT=.*/GRUB_SAVEDEFAULT=true/' /etc/default/grub
  else
    echo 'GRUB_SAVEDEFAULT=true' | sudo tee -a /etc/default/grub >/dev/null
  fi
  sudo update-grub 2>/dev/null || true
fi

# 3. Pin currently running kernel so it always remains available as a safe fallback
RUNNING_KVER="$(uname -r)"
sudo apt-mark hold "linux-image-$RUNNING_KVER" "linux-headers-$RUNNING_KVER" 2>/dev/null || true

# 4. Build DAH and enable Simple / Everyday Mode by default (Pro Mode still available at ?pro=1)
echo "Building DAH..."
(cd "$REPO_DIR" && go build -o "$BIN_DIR/dah" .)

if [ -f "$REPO_DIR/dah.svg" ]; then
  cp "$REPO_DIR/dah.svg" "$ICON_DIR/dah.svg"
fi

cat > "$UNIT_DIR/dah.service" << SERVICE
[Unit]
Description=DAH — Software & Safe System Updates
After=network.target

[Service]
Type=simple
Environment=DAH_SIMPLE=1
ExecStart=$BIN_DIR/dah
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
SERVICE

cat > "$APP_DIR/dah.desktop" << DESKTOP
[Desktop Entry]
Version=1.0
Type=Application
Name=Software & Updates
GenericName=App Store & Updates
Comment=Install apps and update your system safely
Exec=sh -c 'systemctl --user start dah.service >/dev/null 2>&1 || true; for i in $(seq 1 25); do curl -fs http://127.0.0.1:8750 >/dev/null 2>&1 && break; sleep 0.2; done; xdg-open http://127.0.0.1:8750'
Icon=dah
Terminal=false
Categories=System;PackageManager;Settings;
Keywords=apps;updates;software;store;dah;
StartupNotify=false
DESKTOP

if [ -d "$DESKTOP_DIR" ]; then
  cp "$APP_DIR/dah.desktop" "$DESKTOP_DIR/Software & Updates.desktop"
  chmod +x "$DESKTOP_DIR/Software & Updates.desktop"
fi

# 5. Passwordless sudo for DAH safe updates & DKMS kernel checks
echo "$USER ALL=(root) NOPASSWD: /usr/bin/apt-get, /usr/bin/apt-mark, /usr/bin/snap, /usr/sbin/dkms, /usr/sbin/update-grub" | sudo tee /etc/sudoers.d/dah >/dev/null
sudo chmod 0440 /etc/sudoers.d/dah

systemctl --user daemon-reload
systemctl --user enable --now dah.service
systemctl --user restart dah.service
update-desktop-database "$APP_DIR" 2>/dev/null || true
gtk-update-icon-cache -f -t "$HOME/.local/share/icons/hicolor" 2>/dev/null || true

echo ""
echo "Done! Refurb Edition is active:"
echo "  - Customer Everyday View: http://127.0.0.1:8750"
echo "  - Workbench Pro View:     http://127.0.0.1:8750/?pro=1"
