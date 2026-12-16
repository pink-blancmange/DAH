# DAH — Debian App Hub

A lightweight, single-binary local web dashboard for managing all software sources on Debian from one browser tab:

- **Debian Official Repos (`apt`)**
- **Custom Third-Party APT Repos** (automatically detected via `apt-cache policy`)
- **Flatpak (Flathub)** (including one-click Flatpak + Flathub bootstrap)
- **Snap (Snapcraft)** (with automatic `--classic` confinement fallback)
- **Local AppImages** (auto-extracts real `.desktop` app names & icons, tracks GitHub Releases or direct URLs, and adds desktop menu entries)
- **Kernel & DKMS Guard** (pins the running kernel as a fallback, pre-tests new kernels against active DKMS drivers like `wl` / `broadcom-sta`, `facetimehd`, and `nvidia`, and rolls back automatically if a driver fails to build)
- **Pro & Simple Modes** (switch between the full Workbench view and a streamlined Everyday / Refurb Customer view via the header toggle, `DAH_SIMPLE=1`, or `?pro=1` / `?simple=1`)

## Screenshots

### Updates & Multi-Source Overview
![Updates and Multi-Source Overview](docs/updates-overview.png)

### Installed Desktop Applications
![Installed Desktop Applications](docs/installed-apps.png)

### Removal Dependency Preview
![Removal Dependency Preview](docs/remove-preview.png)

### Kernel Hold & DKMS Guard
![Kernel Hold and DKMS Guard](docs/kernel-guard.png)

## Option 1: Install from Source (Recommended)

```bash
git clone https://github.com/pink-blancmange/dah.git
cd dah
./install.sh
```

`install.sh` automatically installs `golang-go` if missing, builds `~/.local/bin/dah`, sets up the desktop launcher and `dah.service`, and offers to configure `/etc/sudoers.d/dah` for passwordless package actions.

## Option 2: Prebuilt Binary (No Go Required)

Download `dah-linux-amd64` (or `dah-linux-arm64`) from the [GitHub Releases](https://github.com/pink-blancmange/dah/releases) page and set up the user service:

```bash
mkdir -p ~/.local/bin ~/.config/systemd/user
curl -fL https://github.com/pink-blancmange/dah/releases/latest/download/dah-linux-amd64 -o ~/.local/bin/dah
chmod +x ~/.local/bin/dah

cat > ~/.config/systemd/user/dah.service << 'SVC'
[Unit]
Description=DAH — Debian App Hub (Local Web UI)
After=network.target

[Service]
Type=simple
ExecStart=%h/.local/bin/dah
Restart=on-failure
RestartSec=3

[Install]
WantedBy=default.target
SVC

systemctl --user daemon-reload
systemctl --user enable --now dah.service
```

To allow passwordless package and safe kernel actions from the web UI, add the sudoers rule:

```bash
echo "$USER ALL=(root) NOPASSWD: /usr/bin/apt-get, /usr/bin/apt-mark, /usr/bin/snap, /usr/sbin/dkms, /usr/sbin/update-grub" | sudo tee /etc/sudoers.d/dah && sudo chmod 0440 /etc/sudoers.d/dah
```

Once running, open `http://127.0.0.1:8750` (or launch **Debian App Hub** from your application menu).

## Option 3: Debian Package (`.deb`)

Download `dah_0.4.0_amd64.deb` from the [GitHub Releases](https://github.com/pink-blancmange/dah/releases) page and install it with `apt`:

```bash
sudo apt install ./dah_0.4.0_amd64.deb && systemctl --user enable --now dah.service
```

## Requirements

- Debian 12 / 13 (`amd64` or `arm64`)

## Configuration

Config is stored at `~/.config/dah/config.json`:

```json
{
  "appImageDir": "/home/user/Applications",
  "dkmsModules": []
}
```

- Leave `"dkmsModules": []` empty to auto-detect all active DKMS modules on your machine, or specify a list such as `["nvidia", "wl"]` in the Kernel tab.

## Notes

- Built primarily around a practical Debian Trixie/Sid + DKMS workflow; feedback and pull requests are welcome, keeping the tool intentionally small and local-first.
