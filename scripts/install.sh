#!/bin/sh
# Copyright 2026 HostAtlas Technologies LLC
# SPDX-License-Identifier: Apache-2.0
#
# smartdisk installer for macOS and Linux:
#
#   curl -fsSL https://releases.smartdisk.io/install.sh | sh
#
# The binary must match its SHA-256 in checksums.txt, and checksums.txt must
# carry the Ed25519 signature of the release key below (the same check
# `smartdisk update` makes). The signature needs an OpenSSL that knows
# Ed25519 (OpenSSL 3 – every current Linux, Homebrew's openssl on macOS);
# macOS' own LibreSSL does not, and without one only the SHA-256 is checked.
#
# Environment:
#   SMARTDISK_VERSION      tag to install, e.g. v0.4.0 (default: latest)
#   SMARTDISK_INSTALL_DIR  target directory (default: /usr/local/bin, using
#                          sudo if needed; else ~/.local/bin)
#   SMARTDISK_BASE_URL     download root (default: https://releases.smartdisk.io)
#   SMARTDISK_REQUIRE_SIGNATURE=1  refuse to install when the signature
#                          cannot be checked (no Ed25519-capable OpenSSL)
#   SMARTDISK_OPENSSL      the openssl to use (default: the first that works)
set -eu

BASE_URL="${SMARTDISK_BASE_URL:-https://releases.smartdisk.io}"
VERSION="${SMARTDISK_VERSION:-latest}"

# Release signing key, base64 Ed25519 – the same as internal/update/release.pub
# (a test keeps them equal). SMARTDISK_PUBLIC_KEY replaces it in tests.
PUBLIC_KEY="${SMARTDISK_PUBLIC_KEY:-0sEMEwLK4Fe9LmG7TsWyzhSrfcNfVrmYean952JzBBU=}"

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

# verify_signature checks checksums.txt against its base64 signature and
# prints ok, bad or none (no OpenSSL here can check Ed25519).
verify_signature() { # checksums signature workdir
	for o in ${SMARTDISK_OPENSSL:-openssl /opt/homebrew/bin/openssl /usr/local/bin/openssl /opt/homebrew/opt/openssl@3/bin/openssl /usr/local/opt/openssl@3/bin/openssl}; do
		command -v "$o" >/dev/null 2>&1 || continue
		# An Ed25519 public key as DER: a fixed 12-byte header, then the 32 key bytes.
		{
			printf '\060\052\060\005\006\003\053\145\160\003\041\000'
			printf '%s' "$PUBLIC_KEY" | "$o" base64 -d -A
		} >"$3/key.der" 2>/dev/null || continue
		tr -d '\r\n' <"$2" | "$o" base64 -d -A >"$3/sig.bin" 2>/dev/null || continue
		if out="$("$o" pkeyutl -verify -pubin -keyform DER -inkey "$3/key.der" -rawin \
			-in "$1" -sigfile "$3/sig.bin" 2>&1)"; then
			echo ok
			return
		fi
		# Only a real verification failure counts as "bad"; anything else means
		# this openssl cannot do Ed25519 (LibreSSL, OpenSSL 1.x): try the next.
		case "$out" in *[Vv]erification\ [Ff]ailure*)
			echo bad
			return
			;;
		esac
	done
	echo none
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
	download "$BASE_URL/$VERSION/checksums.txt.sig" "$tmp/checksums.txt.sig"

	case "$(verify_signature "$tmp/checksums.txt" "$tmp/checksums.txt.sig" "$tmp")" in
		ok) say "Release signature verified." ;;
		bad) fail "the release signature does not match — refusing to install" ;;
		*)
			hint="install the openssl package"
			[ "$os" = darwin ] && hint="brew install openssl (macOS' own LibreSSL cannot check it)"
			[ "${SMARTDISK_REQUIRE_SIGNATURE:-}" = 1 ] &&
				fail "cannot check the release signature: no OpenSSL with Ed25519 found – $hint"
			say "Warning: the release signature could not be checked – no OpenSSL with Ed25519 found."
			say "         Only the SHA-256 is verified. For the full check: $hint, then run this again."
			;;
	esac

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
