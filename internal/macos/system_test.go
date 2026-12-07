// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCellarVersion(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "Cellar", "libusb", "1.0.29", "lib", "libusb-1.0.0.dylib")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "libusb-1.0.0.dylib")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if v := CellarVersion(link); v != "1.0.29" {
		t.Errorf("version %q", v)
	}
	plain := filepath.Join(dir, "plain.dylib")
	_ = os.WriteFile(plain, nil, 0o644)
	if v := CellarVersion(plain); v != "" {
		t.Errorf("outside a Cellar: %q", v)
	}
	if v := CellarVersion(filepath.Join(dir, "missing")); v != "" {
		t.Errorf("missing file: %q", v)
	}
}

func TestFirstExisting(t *testing.T) {
	dir := t.TempDir()
	b := filepath.Join(dir, "b")
	_ = os.WriteFile(b, nil, 0o644)
	if got := FirstExisting([]string{filepath.Join(dir, "a"), b}); got != b {
		t.Errorf("got %q", got)
	}
	if got := FirstExisting([]string{filepath.Join(dir, "a")}); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestDrivedbVersion(t *testing.T) {
	src := "/*\n * drivedb.h\n * $Id: drivedb.h 5714 2025-04-30 12:00:00Z chrfranke $\n */\n"
	if v := DrivedbVersion(strings.NewReader(src)); v != "r5714, 2025-04-30" {
		t.Errorf("version %q", v)
	}
	if v := DrivedbVersion(strings.NewReader(strings.Repeat("x\n", 300) + src)); v != "" {
		t.Errorf("Id line beyond the header found: %q", v)
	}
	if v := DrivedbVersion(strings.NewReader("")); v != "" {
		t.Errorf("empty: %q", v)
	}
}

func TestSmartctlVersion(t *testing.T) {
	out := "smartctl 7.5 2025-04-30 r5714 [Darwin 25.6.0 arm64] (local build)\nCopyright (C) …\n"
	if v := SmartctlVersion(out); v != "7.5 2025-04-30 r5714" {
		t.Errorf("version %q", v)
	}
	if v := SmartctlVersion("smartctl 7.5"); v != "7.5" {
		t.Errorf("short %q", v)
	}
	if v := SmartctlVersion(""); v != "" {
		t.Errorf("empty %q", v)
	}
}
