# DAH — Debian App Hub

A lightweight, single-binary local web dashboard for managing all software sources on Debian from one browser tab:

- **Debian Official Repos (`apt`)**
- **Custom Third-Party APT Repos** (automatically detected via `apt-cache policy`)
- **Flatpak (Flathub)** (including one-click Flatpak + Flathub bootstrap)
- **Snap (Snapcraft)** (with automatic `--classic` confinement fallback)
- **Local AppImages** (auto-extracts real `.desktop` app names & icons, tracks GitHub Releases or direct URLs, and adds desktop menu entries)
- **Kernel & DKMS Guard** (pins the running kernel as a fallback, pre-tests new kernels against active DKMS drivers like `wl` / `broadcom-sta`, `facetimehd`, and `nvidia`, and rolls back automatically if a driver fails to build)
- **Pro & Simple Modes** (switch between the full Workbench view and a streamlined Everyday / Refurb Customer view via the header toggle, `DAH_SIMPLE=1`, or `?pro=1` / `?simple=1`)

## Option 1: Install from Source (Recommended)

```bash
git clone https://github.com/pink-blancmange/dah.git
cd dah
./install.sh
```

`install.sh` automatically installs `golang-go` if missing, builds `~/.local/bin/dah`, sets up the desktop launcher and `dah.service`, and offers to configure `/etc/sudoers.d/dah` for passwordless package actions.

## Option 2: Refurb / Everyday Setup (`DAH_SIMPLE=1`)

For refurbished Macs and PCs where you want a clean, app-focused interface ("Software & Updates") with automatic DKMS driver protection and GRUB fallback configured out of the box:

```bash
git clone https://github.com/pink-blancmange/dah.git
cd dah
./refurb-prep.sh
```

- Opens in **Simple Mode** by default at `http://127.0.0.1:8750` (hiding raw logs and kernel internals behind a clean **Update Everything Safely** workflow).
- Switch to the full **Workbench Pro View** anytime via the header `[ Pro | Simple ]` switch or by opening `http://127.0.0.1:8750/?pro=1`.

## Option 3: Prebuilt Binary (No Go Required)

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
