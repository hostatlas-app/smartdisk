#!/bin/sh
# Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.
#
# smartdisk installer for macOS and Linux:
#
#   curl -fsSL https://releases.smartdisk.io/install.sh | sh
#
# Environment:
#   SMARTDISK_VERSION      tag to install, e.g. v0.4.0 (default: latest)
#   SMARTDISK_INSTALL_DIR  target directory (default: /usr/local/bin, using
#                          sudo if needed; else ~/.local/bin)
#   SMARTDISK_BASE_URL     download root (default: https://releases.smartdisk.io)
set -eu

BASE_URL="${SMARTDISK_BASE_URL:-https://releases.smartdisk.io}"
VERSION="${SMARTDISK_VERSION:-latest}"

say() { printf '%s\n' "$*"; }
fail() { printf 'smartdisk install: %s\n' "$*" >&2; exit 1; }

# shellcheck disable=SC2016 # backticks are part of the ASCII art, not commands
LOGO='
                               _        _  _       _
  ___  _ __ ___    __ _  _ __ | |_   __| |(_) ___ | | __
 / __|| '"'"'_ ` _ \  / _` || '"'"'__|| __| / _` || |/ __|| |/ /
 \__ \| | | | | || (_| || |   | |_ | (_| || |\__ \|   <
 |___/|_| |_| |_| \__,_||_|    \__| \__,_||_||___/|_|\_\
'

detect_platform() {
	case "$(uname -s)" in
		Darwin) os=darwin ;;
		Linux) os=linux ;;
		*) fail "unsupported OS $(uname -s) — smartdisk supports macOS and Linux" ;;
	esac
	case "$(uname -m)" in
		x86_64 | amd64) arch=amd64 ;;
		aarch64 | arm64) arch=arm64 ;;
		*) fail "unsupported architecture $(uname -m)" ;;
	esac
}

download() { # url file
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL --retry 3 -o "$2" "$1"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$2" "$1"
	else
		fail "need curl or wget"
	fi
}

sha256_of() {
	if command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | cut -d' ' -f1
	elif command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | cut -d' ' -f1
	else
		fail "need shasum or sha256sum to verify the download"
	fi
}

# install_binary puts the binary into place. /usr/local/bin is preferred
# because `sudo smartdisk …` (read test, SMART over USB) only finds programs
# on sudo's secure path; sudo is used when the directory is not writable.
install_binary() { # src
	if [ -n "${SMARTDISK_INSTALL_DIR:-}" ]; then
		dir="$SMARTDISK_INSTALL_DIR"
		mkdir -p "$dir"
		mv "$1" "$dir/smartdisk"
	elif [ -w /usr/local/bin ] || { [ ! -e /usr/local/bin ] && [ -w /usr/local ]; }; then
		dir=/usr/local/bin
		mkdir -p "$dir"
		mv "$1" "$dir/smartdisk"
	elif command -v sudo >/dev/null 2>&1 && { [ -t 0 ] || [ -r /dev/tty ]; }; then
		dir=/usr/local/bin
		say "Installing to $dir (sudo may ask for your password)…"
		# </dev/tty only gives sudo a terminal for the password prompt (stdin is
		# the script itself under `curl | sh`); the redirects need no privileges.
		# shellcheck disable=SC2024
		sudo mkdir -p "$dir" </dev/tty
		# shellcheck disable=SC2024
		sudo mv "$1" "$dir/smartdisk" </dev/tty
		# shellcheck disable=SC2024
		sudo chown root:0 "$dir/smartdisk" </dev/tty 2>/dev/null || true
	else
		dir="$HOME/.local/bin"
		mkdir -p "$dir"
		mv "$1" "$dir/smartdisk"
		say "Note: with sudo, call it by its full path: sudo $dir/smartdisk …"
	fi
}

main() {
	detect_platform
	name="smartdisk-$os-$arch"
	tmp="$(mktemp -d)"
	trap 'rm -rf "$tmp"' EXIT INT TERM

	say "$LOGO"
	say "Downloading smartdisk ($VERSION, $os/$arch)…"
	download "$BASE_URL/$VERSION/$name" "$tmp/smartdisk"
	download "$BASE_URL/$VERSION/checksums.txt" "$tmp/checksums.txt"

	want="$(awk -v n="$name" '$2 == n { print $1 }' "$tmp/checksums.txt")"
	[ -n "$want" ] || fail "$name is not listed in checksums.txt"
	got="$(sha256_of "$tmp/smartdisk")"
	[ "$want" = "$got" ] || fail "checksum mismatch for $name — refusing to install"

	chmod 755 "$tmp/smartdisk"
	xattr -d com.apple.quarantine "$tmp/smartdisk" 2>/dev/null || true
	install_binary "$tmp/smartdisk"
	say "Installed smartdisk to $dir/smartdisk"

	case ":$PATH:" in
		*":$dir:"*) ;;
		*) say "Note: $dir is not on your PATH — add: export PATH=\"$dir:\$PATH\"" ;;
	esac
	say ""
	say "Next steps:"
	say "  smartdisk               # choose a disk and show its health report"
	if [ "$os" = linux ]; then
		say "  sudo smartdisk          # reading SMART on Linux needs root"
		say "  smartdisk install       # optional packages (smartmontools, exfatprogs, dosfstools)"
	else
		say "  smartdisk install       # optional helpers (libusb for USB disks, smartmontools)"
	fi
	say "  smartdisk --help        # list commands"
}

main
