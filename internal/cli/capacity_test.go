// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"errors"
	"strings"
	"syscall"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/cli"
)

// stickHarness has an 8 MiB USB disk12 that really stores real bytes.
func stickHarness(t *testing.T, real int64) *harness {
	h := newHarness(t).root()
	small := *elementsDisk
	small.Size = 8 * MiB
	h.sys.disks[2] = &small
	h.sys.stick = &fakeStick{data: make([]byte, real)}
	h.sys.location = cli.Location{Disks: []string{"disk0"}}
	return h
}

func TestCapacityOfAGenuineStick(t *testing.T) {
	h := stickHarness(t, 8*MiB)
	code := h.run("capacity", "disk12", "-confirm", "disk12")
	h.expect(t, code, 0, []string{
		"Capacity test disk12", "Everything on disk12 is erased.",
		"Really stores           8.4 MB", `Formatted               exFAT "Untitled"`, "GOOD", "genuine – all 8.4 MB",
		"Documented by SmartDisk",
	}, []string{"Unmounting disk12", "Writing disk12", "Formatting disk12 as exFAT"})
	if strings.Join(h.sys.formats, ",") != "disk12 0" || !h.sys.stick.closed || strings.Join(h.sys.volumeCalls, ",") != "unmount disk12" {
		t.Errorf("formats %v, volumes %v", h.sys.formats, h.sys.volumeCalls)
	}
}

func TestCapacityOfACounterfeitStick(t *testing.T) {
	h := stickHarness(t, 3*MiB)
	code := h.run("capacity", "disk12", "-confirm", "disk12")
	h.expect(t, code, 3, []string{
		"Really stores           3.1 MB", "Overwritten             5.2 MB – writes wrapped around after 3.1 MB",
		"First problem           at 0 B", "the first 3.1 MB – the rest stays unused", "BAD", "counterfeit – only 3.1 MB of 8.4 MB really exist",
	}, []string{"Formatting the first 3.1 MB of disk12 as exFAT"})
	if strings.Join(h.sys.formats, ",") != "disk12 3145728" {
		t.Errorf("formats %v", h.sys.formats)
	}

	h = stickHarness(t, 3*MiB)
	h.sys.formatErr = errors.New("diskutil: busy")
	h.expect(t, h.run("capacity", "disk12", "-confirm", "disk12"), 3, []string{"Formatted               failed – diskutil: busy"}, nil)

	h = stickHarness(t, 3*MiB)
	h.expect(t, h.run("capacity", "disk12", "-confirm", "disk12", "-no-format"), 3, nil, nil)
	if len(h.sys.formats) != 0 || strings.Contains(h.out(), "Formatted") {
		t.Errorf("formatted with -no-format: %v", h.sys.formats)
	}
}

func TestCapacityOfAStickWithNothingUsable(t *testing.T) {
	h := stickHarness(t, 512<<10) // half a MiB: less than the smallest volume
	h.expect(t, h.run("capacity", "disk12", "-confirm", "disk12"), 3, []string{"counterfeit"}, nil)
	if len(h.sys.formats) != 0 {
		t.Errorf("formatted %v", h.sys.formats)
	}
}

func TestCapacityAsksFirst(t *testing.T) {
	h := stickHarness(t, 8*MiB).interactive("disk12\n")
	h.expect(t, h.run("capacity", "disk12"), 0, []string{"Type disk12 to erase it:", "genuine"}, nil)
	h = stickHarness(t, 8*MiB).interactive("y\n")
	h.expect(t, h.run("capacity", "disk12"), 0, []string{"Nothing was changed."}, nil)
	if len(h.sys.volumeCalls) != 0 {
		t.Error("touched the disk without a confirmation")
	}
}

func TestCapacityRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(h *harness)
		args []string
		code int
		err  string
	}{
		{"internal disk", nil, []string{"capacity", "disk0", "-confirm", "disk0"}, 1, "disk0 is an internal disk – only USB sticks"},
		{"system disk", func(h *harness) { h.sys.location.Disks = []string{"disk12"} }, nil, 1, "disk12 holds the running system"},
		{"no location", func(h *harness) { h.sys.locationErr = errors.New("statfs failed") }, nil, 1, "finding the system disk"},
		{"no confirmation", nil, []string{"capacity", "disk12"}, 1, "confirm it with -confirm disk12"},
		{"wrong confirmation", nil, []string{"capacity", "disk12", "-confirm", "disk4"}, 1, "confirm it with -confirm disk12"},
		{"not root", func(h *harness) { h.app.Euid = 501 }, nil, 1, "sudo smartdisk capacity disk12"},
		{"usage", nil, []string{"capacity"}, 2, "Usage: sudo smartdisk capacity"},
		{"bad flag", nil, []string{"capacity", "disk12", "-x"}, 2, "Usage: sudo smartdisk capacity"},
		{"unknown disk", nil, []string{"capacity", "disk9"}, 1, "disk disk9 not found"},
		{"busy", func(h *harness) { h.sys.unmountErr = errors.New("busy") }, nil, 1, "disk12 could not be unmounted"},
		{"permission", func(h *harness) { h.sys.rwErr = syscall.EPERM }, nil, 1, "Full Disk Access"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := stickHarness(t, 8*MiB)
			if c.mod != nil {
				c.mod(h)
			}
			args := c.args
			if args == nil {
				args = []string{"capacity", "disk12", "-confirm", "disk12"}
			}
			h.expect(t, h.run(args...), c.code, nil, []string{c.err})
			if h.sys.stick.data[0] != 0 || len(h.sys.formats) != 0 {
				t.Error("wrote to the disk")
			}
		})
	}
	// A disk that could not be opened gets its volumes back.
	h := stickHarness(t, 8*MiB)
	h.sys.rwErr = syscall.EPERM
	h.run("capacity", "disk12", "-confirm", "disk12")
	if strings.Join(h.sys.volumeCalls, ",") != "unmount disk12,mount disk12" {
		t.Errorf("volumes %v", h.sys.volumeCalls)
	}
}

func TestCapacityStopped(t *testing.T) {
	h := stickHarness(t, 8*MiB)
	h.expect(t, h.runCancelled("capacity", "disk12", "-confirm", "disk12"), 130,
		[]string{"Stopped – the disk has no file system now", "stopped"}, nil)
	if len(h.sys.formats) != 0 {
		t.Error("formatted a stopped test")
	}
}

func TestJSONCapacity(t *testing.T) {
	h := stickHarness(t, 3*MiB)
	if code := h.run("capacity", "--json", "disk12", "-confirm", "disk12"); code != 3 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	ev := events(t, h)
	if ev[0].Type != "step" || ev[0].Message != "Unmounting disk12 …" {
		t.Errorf("first %+v", ev[0])
	}
	phases := map[string]bool{}
	var final api.Event
	for _, e := range ev {
		if e.Type == "progress" {
			phases[e.Phase] = true
			final = e
			if len(e.Map) != 320 {
				t.Errorf("map %q", e.Map)
			}
		}
	}
	if !phases["write"] || !phases["verify"] || final.Percent != 100 || final.BadBytes != 5*MiB {
		t.Errorf("phases %v, last %+v", phases, final)
	}
	c := last(t, ev).Capacity
	if c == nil || c.GoodBytes != 3*MiB || c.UsableBytes != 3*MiB || c.WrapBytes != 3*MiB || c.FirstBad == nil || *c.FirstBad != 0 ||
		!c.Formatted || c.Level != "BAD" || !strings.HasPrefix(c.Verdict, "counterfeit") || len(c.Map) != 320 {
		t.Fatalf("result %+v", c)
	}

	h = stickHarness(t, 8*MiB)
	h.sys.formatErr = errors.New("diskutil: busy")
	h.run("capacity", "--json", "disk12", "-confirm", "disk12")
	if c := last(t, events(t, h)).Capacity; c == nil || c.Formatted || c.FormatError != "diskutil: busy" || c.FirstBad != nil || c.Level != "GOOD" {
		t.Errorf("format error %+v", c)
	}

	for _, c := range []struct {
		mod  func(h *harness)
		args []string
		code int
		err  string
	}{
		{nil, []string{"capacity", "--json"}, 2, "usage: smartdisk capacity --json"},
		{nil, []string{"capacity", "--json", "disk9", "-confirm", "disk9"}, 1, "disk9"},
		{func(h *harness) { h.app.Euid = 501 }, nil, 1, "administrator rights"},
		{nil, []string{"capacity", "--json", "disk12"}, 1, "-confirm disk12"},
		{func(h *harness) { h.sys.unmountErr = errors.New("busy") }, nil, 1, "could not be unmounted"},
	} {
		h := stickHarness(t, 8*MiB)
		if c.mod != nil {
			c.mod(h)
		}
		args := c.args
		if args == nil {
			args = []string{"capacity", "--json", "disk12", "-confirm", "disk12"}
		}
		code := h.run(args...)
		if e := last(t, events(t, h)); code != c.code || e.Type != "error" || !strings.Contains(e.Error, c.err) {
			t.Errorf("%v: exit %d, %+v", args, code, e)
		}
	}
}
