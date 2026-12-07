// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// ErrNoSmartctl means smartctl is not installed.
var ErrNoSmartctl = errors.New("smartctl not found – install it with: smartdisk install")

// SmartctlLocations are checked when smartctl is not on PATH (sudo often
// resets PATH); the last two are where Linux distributions put it.
var SmartctlLocations = []string{"/opt/homebrew/bin/smartctl", "/usr/local/bin/smartctl", "/opt/local/sbin/smartctl", "/usr/sbin/smartctl", "/usr/local/sbin/smartctl"}

// FindSmartctl returns the path of smartctl or "".
func FindSmartctl(lookPath func(string) (string, error), exists func(string) bool) string {
	if p, err := lookPath("smartctl"); err == nil {
		return p
	}
	for _, p := range SmartctlLocations {
		if exists(p) {
			return p
		}
	}
	return ""
}

// SmartctlPath finds smartctl on this system.
func SmartctlPath() string {
	return FindSmartctl(exec.LookPath, func(p string) bool { _, err := os.Stat(p); return err == nil })
}

// ParseSmartctl interprets `smartctl --json -x` output. smartctl's exit
// status is a bitmask in which only bits 0 and 1 mean "could not talk to the
// device"; the other bits describe the disk's state and are not errors here.
// Data is returned together with the error when smartctl said something.
func ParseSmartctl(out []byte) (*smart.Data, error) {
	if len(out) == 0 {
		return nil, errors.New("smartctl produced no output")
	}
	var d smart.Data
	if err := json.Unmarshal(out, &d); err != nil {
		return nil, fmt.Errorf("cannot parse smartctl output: %w", err)
	}
	d.SmartctlJSON = out
	d.Source = "smartctl"
	if d.Smartctl.ExitStatus&0x3 != 0 && !d.HasSMART() {
		msg := "device does not respond to SMART commands"
		for _, m := range d.Smartctl.Messages {
			if m.Severity == "error" && m.String != "" {
				msg = m.String
				break
			}
		}
		return &d, errors.New(msg)
	}
	return &d, nil
}

// Smartctl reads SMART data with smartctl.
type Smartctl struct {
	Path string
	Run  Runner
}

// Read runs smartctl for a disk. A non-zero exit status is expected for
// disks with problems, so only the JSON decides.
func (s Smartctl) Read(ctx context.Context, id string) (*smart.Data, error) {
	if s.Path == "" {
		return nil, ErrNoSmartctl
	}
	out, err := s.Run(ctx, s.Path, "--json", "-x", id)
	if len(out) == 0 {
		return nil, fmt.Errorf("smartctl produced no output: %w", err)
	}
	return ParseSmartctl(out)
}
