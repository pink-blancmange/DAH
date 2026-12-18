# DAH — Debian App Hub

A lightweight, single-binary local web dashboard for managing software sources on Debian from one browser tab:

- **Debian Official Repos (`apt`)**
- **Custom Third-Party APT Repos** — automatically detected via `apt-cache policy`
- **Flatpak (Flathub)** — including one-click Flatpak + Flathub bootstrap
- **Snap (Snapcraft)** — with automatic `--classic` confinement fallback
- **Local AppImages** — auto-extracts real `.desktop` app names & icons, tracks GitHub Releases or direct URLs, and adds desktop menu entries
- **Kernel & DKMS Guard** — automatic keep-3 retention, 7-day DKMS retry cooldown, newest-first ordering, one-shot **Boot This Kernel** actions, and pre-testing against active DKMS modules (`wl` / `broadcom-sta`, `facetimehd`, `nvidia`)
- **Pro & Simple Modes** — switch between the full Workbench view and a streamlined Everyday view via the header toggle

## Screenshots

### Updates & Multi-Source Overview
![Updates and Multi-Source Overview](docs/updates-overview.png)

### Installed Desktop Applications
![Installed Desktop Applications](docs/installed-apps.png)

### Removal Dependency Preview
![Removal Dependency Preview](docs/remove-preview.png)

### Kernel Hold & DKMS Guard
![Kernel Hold and DKMS Guard](docs/kernel-guard.png)

## Privileges & Authentication

Privileged actions (updates, repairs, installs/removals, kernel/DKMS operations) use a **password prompt by default** via `pkexec` (Polkit) on desktop sessions—no manual `/etc/sudoers.d/` edits required. If passwordless `sudo` (`sudo -n`) is already configured, DAH uses that first.

Passwordless `sudo` isn't recommended for most public or desktop installs; only consider it if you need unattended automation on a locked-down machine.

## Installation

### Option 1: Debian Package (`.deb`) — Recommended

Download `dah_0.5.2_amd64.deb` (and its `.sha256` checksum) from [GitHub Releases](https://github.com/pink-blancmange/dah/releases), verify, and install:

```bash
sha256sum -c dah_0.5.2_amd64.deb.sha256
sudo apt install ./dah_0.5.2_amd64.deb
```

### Option 2: Prebuilt Binary (No Go Required)

Download `dah-linux-amd64` from GitHub Releases and set up the user service:

```bash
mkdir -p ~/.local/bin ~/.config/systemd/user
curl -fL [https://github.com/pink-blancmange/dah/releases/latest/download/dah-linux-amd64](https://github.com/pink-blancmange/dah/releases/latest/download/dah-linux-amd64) -o ~/.local/bin/dah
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

### Option 3: Install from Source

```bash
git clone [https://github.com/pink-blancmange/dah.git](https://github.com/pink-blancmange/dah.git)
cd dah
./install.sh
```

`install.sh` installs `golang-go` if missing, builds `~/.local/bin/dah`, sets up the desktop launcher and `dah.service`, and leaves privilege prompts to Polkit/`pkexec` unless you explicitly opt into sudoers rules.

Once running, open `http://127.0.0.1:8750` (or launch **Debian App Hub** from your application menu).

### Optional: Unattended `sudoers` (Power Users Only)

If you specifically want passwordless elevation and accept the trade-off:

```bash
echo "$USER ALL=(root) NOPASSWD: /usr/bin/apt-get, /usr/bin/apt-mark, /usr/bin/snap, /usr/sbin/dkms, /usr/sbin/update-grub" | sudo tee /etc/sudoers.d/dah && sudo chmod 0440 /etc/sudoers.d/dah
```

## Requirements

- Debian 12 / 13 (`amd64`; `arm64` can be built from source)
- Polkit / `pkexec` for GUI password prompts on desktop installs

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
