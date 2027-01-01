#!/usr/bin/env bash
set -euo pipefail

PKG_NAME="dah"
VERSION="${1:-0.8.2}"
ARCH="${2:-amd64}"
OUT_DIR="dist"
PKG_ROOT="build/${PKG_NAME}_${VERSION}_${ARCH}"

echo "Building ${PKG_NAME} v${VERSION} (${ARCH})..."
rm -rf "${PKG_ROOT}"
mkdir -p "${PKG_ROOT}/DEBIAN" "${PKG_ROOT}/usr/bin" "${PKG_ROOT}/usr/share/applications" "${PKG_ROOT}/usr/share/pixmaps" "${PKG_ROOT}/usr/lib/systemd/user"

CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" go build -trimpath -ldflags="-s -w -X main.buildVersion=${VERSION}" -o "${PKG_ROOT}/usr/bin/dah" .

cat > "${PKG_ROOT}/DEBIAN/control" <<EOF
Package: ${PKG_NAME}
Version: ${VERSION}
Section: utils
Priority: optional
Architecture: ${ARCH}
Maintainer: pink-blancmange
Description: DAH — Debian App Hub local web UI and Go daemon
EOF

if [ -f "web/dah-icon.png" ]; then
  install -m 644 "web/dah-icon.png" "${PKG_ROOT}/usr/share/pixmaps/dah.png"
fi

cat > "${PKG_ROOT}/usr/share/applications/dah.desktop" <<EOF
[Desktop Entry]
Type=Application
Name=Debian App Hub
Exec=/usr/bin/dah
Icon=dah
Terminal=false
Categories=System;PackageManager;
EOF


cat > "${PKG_ROOT}/usr/lib/systemd/user/dah.service" <<EOF
[Unit]
Description=DAH — Debian App Hub
After=network.target

[Service]
Type=simple
ExecStart=/usr/bin/dah
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
EOF

mkdir -p "${OUT_DIR}"
cat > "${PKG_ROOT}/DEBIAN/postinst" <<'EOF'
#!/usr/bin/env bash
set -e
if command -v update-desktop-database >/dev/null 2>&1; then
  update-desktop-database /usr/share/applications >/dev/null 2>&1 || true
fi
if [ -d /run/systemd/system ]; then
  echo "DAH user unit installed at /usr/lib/systemd/user/dah.service"
  echo "To enable/restart for your session: systemctl --user daemon-reload && systemctl --user restart dah.service"
fi
exit 0
EOF
chmod 0755 "${PKG_ROOT}/DEBIAN/postinst"

dpkg-deb --build --root-owner-group "${PKG_ROOT}" "${OUT_DIR}/${PKG_NAME}_${VERSION}_${ARCH}.deb"
echo "Built ${OUT_DIR}/${PKG_NAME}_${VERSION}_${ARCH}.deb"
