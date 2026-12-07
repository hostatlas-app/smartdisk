// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/cli"
)

// runsFrom puts the engine (/usr/local/bin/smartdisk in the harness) on disk.
func runsFrom(h *harness, disk string) *harness {
	h.sys.locations = map[string]cli.Location{
		"/usr/local/bin": {Disks: []string{disk}},
		"/":              {Disks: []string{"disk0"}},
	}
	return h
}

const ownDisk = "SmartDisk itself runs from disk12"

func TestNothingTakesTheDiskSmartDiskRunsFrom(t *testing.T) {
	for _, args := range [][]string{
		{"usb", "disk12"},
		{"selftest", "disk12"},
		{"capacity", "disk12", "-confirm", "disk12"},
		{"format", "disk12", "-confirm", "disk12"},
		{"wipe", "disk12", "-confirm", "disk12"},
	} {
		h := runsFrom(stickHarness(t, 8*MiB), "disk12")
		h.run(args...)
		if !strings.Contains(h.out()+h.err(), ownDisk) {
			t.Errorf("%v: %s%s", args, h.out(), h.err())
		}
		if h.sys.sessions != 0 || len(h.sys.volumeCalls) != 0 || len(h.sys.formats) != 0 || h.sys.stick.data[0] != 0 {
			t.Errorf("%v touched the disk: sessions %d, volumes %v", args, h.sys.sessions, h.sys.volumeCalls)
		}
	}
	h := runsFrom(stickHarness(t, 8*MiB), "disk12")
	h.run("usb", "--json", "disk12")
	if e := last(t, events(t, h)); e.Type != "error" || !strings.Contains(e.Error, ownDisk) {
		t.Errorf("json usb: %+v", e)
	}
	// Another disk is fine.
	h = runsFrom(stickHarness(t, 8*MiB), "disk4")
	h.expect(t, h.run("format", "disk12", "-confirm", "disk12"), 0, []string{"Formatted"}, nil)
}

func TestRescueAndRepairOfTheDiskSmartDiskRunsFrom(t *testing.T) {
	r, img := rescueHarness(t)
	r.sys.locations = map[string]cli.Location{"/usr/local/bin": {Disks: []string{"disk0"}}}
	r.expect(t, r.run("rescue", "disk0", img), 1, nil, []string{"SmartDisk itself runs from disk0"})
	if len(r.sys.volumeCalls) != 0 {
		t.Errorf("rescue unmounted %v", r.sys.volumeCalls)
	}

	h := runsFrom(repairHarness(t, MiB), "disk1")
	h.expect(t, h.run("repair", "disk1", "-confirm", "disk1"), 1, nil, []string{"SmartDisk itself runs from disk1"})
	if len(h.sys.volumeCalls) != 0 || len(h.sys.rw.writes) != 0 {
		t.Error("repair touched the disk")
	}
}

func TestOwnDiskUnknown(t *testing.T) {
	// Where SmartDisk runs cannot be found out: nothing is refused for it.
	h := stickHarness(t, 8*MiB)
	h.app.Executable = func() (string, error) { return "", errors.New("no path") }
	h.expect(t, h.run("format", "disk12", "-confirm", "disk12"), 0, []string{"Formatted"}, nil)
}
