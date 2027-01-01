# DAH — Debian App Hub

A lightweight, local-first web UI and Go daemon for managing packages, updates, kernels, and DKMS on Debian from one browser tab:

- **Debian Official Repos (`apt`)**
- **Custom Third-Party APT Repos** — automatically detected via `apt-cache policy`
- **Flatpak (Flathub)** — including one-click bootstrap (runtime extensions such as `codecs-extra` may only appear during a full update pass)
- **Snap (Snapcraft)** — with automatic `--classic` confinement fallback
- **Local AppImages** — auto-extracts `.desktop` names & icons, tracks GitHub Releases or direct URLs, and creates desktop menu entries
- **Kernel & DKMS Guard** — active background build tracking (avoids false failure alerts mid-compile), EFI/initramfs checks, one-shot GRUB reboot testing, opt-in 3-kernel pruning in **Clean Unused**, and opt-in auto-hold (`DAH_AUTO_HOLD=1`)
- **Pro & Simple Modes** — switch between Workbench and Everyday views in the header

## Screenshots

### Updates & Multi-Source Overview
![Updates and Multi-Source Overview](docs/updates-overview.png)

### Installed Desktop Applications
![Installed Desktop Applications](docs/installed-apps.png)

### Removal Dependency Preview
![Removal Dependency Preview](docs/remove-preview.png)

### Kernel & DKMS Guard
![Kernel and DKMS Guard](docs/kernel-guard.png)

## Privileges & Authentication

DAH binds to `127.0.0.1:8750` by default and uses CSRF tokens and same-origin checks on mutations. Privileged actions check for passwordless `sudo -n` first, then fall back to `pkexec` (Polkit) on desktop sessions.

Passwordless `sudo` isn't recommended for most public or desktop installs; only consider it if you need unattended automation on a locked-down machine.

## Installation

### Option 1: Debian Package (`.deb`) — Recommended

Download `dah_0.8.1_amd64.deb` from [GitHub Releases](https://github.com/pink-blancmange/DAH/releases) and install:

```bash
sudo apt install ./dah_0.8.1_amd64.deb
```

After installing, launch **Debian App Hub** from your app menu or start the user service:

```bash
systemctl --user daemon-reload && systemctl --user enable --now dah.service
```

### Option 2: Build from Source

```bash
git clone https://github.com/pink-blancmange/DAH.git
cd dah
go vet ./...
go build -o dah .
```

Once running, open `http://127.0.0.1:8750` (or launch **Debian App Hub** from your application menu).

### Optional: Unattended `sudoers` (Power Users Only)

If you want unattended kernel/APT actions without prompts:

```bash
sudo tee /etc/sudoers.d/dah >/dev/null <<EOF
$USER ALL=(root) NOPASSWD: /usr/bin/apt-get, /usr/bin/apt-mark, /usr/bin/dpkg, /usr/sbin/dkms, /usr/sbin/grub-reboot, /bin/systemctl
EOF
sudo chmod 0440 /etc/sudoers.d/dah
```

## Requirements

- Debian 12 / 13 (`amd64`)
- Polkit / `pkexec` for GUI password prompts on desktop installs

## Configuration

Config is stored at `~/.config/dah/config.json`:

```json
{
  "appImageDir": "/home/user/Applications",
  "dkmsModules": []
}
```

Leave `"dkmsModules": []` empty to auto-detect all active DKMS modules on your machine, or specify a list such as `["nvidia", "wl"]` in the Kernel tab. Set `DAH_AUTO_HOLD=1` in the service environment if you also want automatic `apt-mark hold` on flagged kernel metapackages.

## Recovery & Caveats

- DKMS reporting `installed` does not guarantee Xorg/Wayland, power management, or Wi-Fi behavior on pinned or legacy drivers.
- No software guard can recover a headless hang, corrupted `/boot/efi` partition, or bad `initramfs` without local console or live USB media.

## Notes

Built primarily around a practical Debian Trixie/Sid + DKMS workflow; feedback and pull requests are welcome, keeping the tool intentionally small and local-first.
