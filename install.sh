#!/bin/sh
# Install terminal-share from a GitHub release (Linux and macOS).
#
#   curl -fsSL https://raw.githubusercontent.com/terminal-share/terminal-share/main/install.sh | sh
#
# Downloads the binary for this OS and CPU, checks it against the release's
# checksums.txt, and installs it.
#
# Environment:
#   VERSION=v0.1.0      install this release instead of the latest
#   INSTALL_DIR=/path   where to put the binary (default: /usr/local/bin if
#                       writable, otherwise ~/.local/bin)
#   BASE_URL=https://.. download from a mirror holding the release files
set -eu

REPO="terminal-share/terminal-share"

fail() { echo "install.sh: $*" >&2; exit 1; }
command -v curl >/dev/null 2>&1 || fail "curl is required"

case "$(uname -s)" in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) fail "unsupported OS $(uname -s) (Linux and macOS only)" ;;
esac
case "$(uname -m)" in
  x86_64 | amd64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) fail "unsupported CPU $(uname -m) (amd64 and arm64 only)" ;;
esac

file="terminal-share_${os}_${arch}"
if [ -n "${BASE_URL:-}" ]; then
  base="$BASE_URL"
elif [ -n "${VERSION:-}" ]; then
  base="https://github.com/$REPO/releases/download/$VERSION"
else
  base="https://github.com/$REPO/releases/latest/download"
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM
echo "Downloading $base/$file"
curl -fsSL -o "$tmp/$file" "$base/$file"
curl -fsSL -o "$tmp/checksums.txt" "$base/checksums.txt"

expected=$(grep " $file\$" "$tmp/checksums.txt" | cut -d' ' -f1)
[ -n "$expected" ] || fail "$file is not listed in checksums.txt"
if command -v sha256sum >/dev/null 2>&1; then
  actual=$(sha256sum "$tmp/$file" | cut -d' ' -f1)
else
  actual=$(shasum -a 256 "$tmp/$file" | cut -d' ' -f1)
fi
[ "$expected" = "$actual" ] || fail "checksum mismatch for $file"

dir="${INSTALL_DIR:-}"
if [ -z "$dir" ]; then
  if [ -w /usr/local/bin ]; then dir=/usr/local/bin; else dir="$HOME/.local/bin"; fi
fi
mkdir -p "$dir"
install -m 755 "$tmp/$file" "$dir/terminal-share"
echo "Installed $dir/terminal-share ($("$dir/terminal-share" version 2>/dev/null || echo "version unknown"))"

case ":$PATH:" in
  *":$dir:"*) ;;
  *) echo "Note: $dir is not in your PATH." ;;
esac
echo
echo "Next: terminal-share setup"
