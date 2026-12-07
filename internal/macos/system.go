// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// CellarVersion derives a Homebrew package version from a symlinked path
// such as /opt/homebrew/lib/libusb-1.0.0.dylib → …/Cellar/libusb/1.0.30/….
func CellarVersion(p string) string {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	parts := strings.Split(real, string(filepath.Separator))
	for i, part := range parts {
		if part == "Cellar" && i+2 < len(parts) {
			return parts[i+2]
		}
	}
	return ""
}

// FirstExisting returns the first path that exists, or "".
func FirstExisting(paths []string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

var drivedbIDRe = regexp.MustCompile(`\$Id: drivedb\.h (\d+) (\S+)`)

// DrivedbVersion reads the revision from the $Id$ line near the top of drivedb.h.
func DrivedbVersion(r io.Reader) string {
	sc := bufio.NewScanner(r)
	for i := 0; i < 200 && sc.Scan(); i++ {
		if m := drivedbIDRe.FindStringSubmatch(sc.Text()); m != nil {
			return "r" + m[1] + ", " + m[2]
		}
	}
	return ""
}

// SmartctlVersion turns the first line of `smartctl --version`
// ("smartctl 7.5 2025-04-30 r5714 [Darwin …]") into "7.5 2025-04-30 r5714".
func SmartctlVersion(out string) string {
	ver := strings.TrimPrefix(strings.SplitN(strings.TrimSpace(out), "\n", 2)[0], "smartctl ")
	if i := strings.Index(ver, " ["); i > 0 {
		ver = ver[:i]
	}
	return ver
}

// BrewLocations are checked when brew is not on PATH.
var BrewLocations = []string{"/opt/homebrew/bin/brew", "/usr/local/bin/brew"}
