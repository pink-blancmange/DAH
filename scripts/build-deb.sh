#!/usr/bin/env bash
set -euo pipefail

VERSION="${1:-0.6.1}"
ARCH="amd64"
PKG_NAME="dah"
OUT_DIR="dist"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

echo "Building ${PKG_NAME} v${VERSION} (${ARCH})..."
mkdir -p "$OUT_DIR"

# 1. Build static-friendly binary
CGO_ENABLED=0 GOARCH="$ARCH" go build -trimpath -ldflags="-s -w" -o "$STAGE/usr/bin/${PKG_NAME}" .

# 2. Debian package metadata
mkdir -p "$STAGE/DEBIAN"
cat << CONTROL > "$STAGE/DEBIAN/control"
Package: ${PKG_NAME}
Version: ${VERSION}
Section: utils
Priority: optional
Architecture: ${ARCH}
Maintainer: pink-blancmange
Depends: curl, polkitd | policykit-1
Recommends: flatpak
Description: DAH — Debian App Hub (Local Web UI)
 Lightweight local web UI for managing Debian apps and Flatpaks
 at http://127.0.0.1:8750.
CONTROL

cat << 'POSTINST' > "$STAGE/DEBIAN/postinst"
#!/bin/sh
set -e
if [ "$1" = "configure" ]; then
    echo "DAH installed. To enable and start for your user, run:"
    echo "  systemctl --user daemon-reload"
    echo "  systemctl --user enable --now dah.service"
fi
exit 0
POSTINST
chmod 0755 "$STAGE/DEBIAN/postinst"

# 3. systemd user unit
mkdir -p "$STAGE/usr/lib/systemd/user"
cat << 'SERVICE' > "$STAGE/usr/lib/systemd/user/dah.service"
[Unit]
Description=DAH — Debian App Hub (Local Web UI)
After=default.target

[Service]
Type=simple
ExecStart=/usr/bin/dah
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
SERVICE

# 4. Desktop launcher (with 5-second curl readiness check)
mkdir -p "$STAGE/usr/share/applications"
cat << 'DESKTOP' > "$STAGE/usr/share/applications/dah.desktop"
[Desktop Entry]
Type=Application
Name=DAH — Debian App Hub
Comment=Local Web UI for managing Debian apps and Flatpaks
Exec=sh -c 'systemctl --user start dah.service 2>/dev/null || true; for i in 1 2 3 4 5; do curl -fsS http://127.0.0.1:8750 >/dev/null 2>&1 && break; sleep 1; done; xdg-open http://127.0.0.1:8750'
Icon=dah
Terminal=false
Categories=System;Utility;
DESKTOP

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ICON_SRC="${SCRIPT_DIR}/../dah.svg"

mkdir -p "$STAGE/usr/share/icons/hicolor/scalable/apps"
cp "$ICON_SRC" "$STAGE/usr/share/icons/hicolor/scalable/apps/dah.svg"

# 5. Permissions & build
chmod 0755 "$STAGE/usr/bin/${PKG_NAME}"
chmod 0644 "$STAGE/usr/lib/systemd/user/dah.service"
chmod 0644 "$STAGE/usr/share/applications/dah.desktop"
chmod 0644 "$STAGE/usr/share/icons/hicolor/scalable/apps/dah.svg"

DEB_PATH="${OUT_DIR}/${PKG_NAME}_${VERSION}_${ARCH}.deb"
dpkg-deb --root-owner-group --build "$STAGE" "$DEB_PATH"

echo "Built: ${DEB_PATH}"