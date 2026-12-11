# Install

[← README](../README.md)

Releases hold one binary per platform, `terminal-share_{linux,darwin}_{amd64,arm64}`, and `checksums.txt`. Nothing else is needed: no archive, no package, no configuration file (the defaults are built in).

## With install.sh

Picks the binary for this machine, verifies its checksum, and installs it to `/usr/local/bin` if writable, otherwise `~/.local/bin`:

```bash
curl -fsSL https://raw.githubusercontent.com/terminal-share/terminal-share/main/install.sh | sh
```

- **A specific release:** `curl -fsSL …/install.sh | VERSION=v0.1.0 sh`
- **Another folder:** `curl -fsSL …/install.sh | INSTALL_DIR=~/bin sh`

## Direct download

The latest release, for this OS and CPU:

```bash
curl -fsSLo terminal-share "https://github.com/terminal-share/terminal-share/releases/latest/download/terminal-share_$(uname -s | tr '[:upper:]' '[:lower:]')_$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')"
chmod +x terminal-share && sudo mv terminal-share /usr/local/bin/
```

- **No sudo:** move it to `~/.local/bin` instead.
- **A specific release:** replace `latest/download` with `download/v0.1.0`.
- **Checksum:** compare `sha256sum terminal-share` (macOS: `shasum -a 256`) with the line for your file in the release's `checksums.txt`. `install.sh` does this for you.
- **Browser download on macOS:** remove the quarantine flag first: `xattr -d com.apple.quarantine terminal-share`.

## Upgrade and remove

Upgrade by running the same command again. Remove by deleting the binary (and `terminal-share service uninstall` first, if you installed the service).

## Other ways

- **From source** (Go 1.26+): `make install-user` (to `~/.local/bin`) or `sudo make install` (also creates `/etc/terminal-share/config.toml` and `conf.d/`).
- **Provenance:** `gh attestation verify terminal-share_linux_amd64 --repo terminal-share/terminal-share` checks that a binary was built by this repository's release workflow.

## Always-on server

By default the server starts with the first share and stops when idle. To keep it running instead (systemd user unit on Linux, launchd agent on macOS; runs as the user, never as root):

```bash
terminal-share service install
terminal-share service uninstall
```
