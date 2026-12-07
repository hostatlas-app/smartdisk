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
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// pendingData is the WD's data with n sectors waiting for reallocation.
func pendingData(t *testing.T, n int64) *smart.Data {
	d := elementsData(t)
	d.Attr(197).Raw.Value = n
	return d
}

// repairHarness has an 8 MiB disk1 with unreadable sectors at bad, a system
// on disk0, and SMART answers of 8 pending sectors before and 0 after.
func repairHarness(t *testing.T, bad ...int64) *harness {
	h := newHarness(t).root()
	small := *sataDisk
	small.Size = 8 * MiB
	h.sys.disks[1] = &small
	h.sys.rw = newRWDisk(8*MiB, bad...)
	h.sys.location = cli.Location{Disks: []string{"disk0"}}
	h.sys.reads["disk1"] = []*smart.Data{pendingData(t, 8), pendingData(t, 0)}
	return h
}

func TestRepairRewritesOnlyUnreadableSectors(t *testing.T) {
	h := repairHarness(t, MiB+512, 5*MiB)
	code := h.run("repair", "disk1", "-confirm", "disk1")
	h.expect(t, code, 0, []string{
		"Repair disk1", "What was stored in those sectors is lost",
		"Rewritten               2", "Still unreadable        0", "repaired",
		"Pending sectors         8 → 0", "CAUTION", "2 places rewritten",
	}, []string{"Unmounting disk1", "Mounting disk1 again"})
	if w := h.sys.rw.writes; len(w) != 2 || w[0] != MiB || w[1] != 5*MiB {
		t.Errorf("writes %v", w)
	}
	if !h.sys.rw.closed || strings.Join(h.sys.volumeCalls, ",") != "unmount disk1,mount disk1" {
		t.Errorf("closed %v, volumes %v", h.sys.rw.closed, h.sys.volumeCalls)
	}
	// The readable sector next to the bad one kept its contents.
	if h.sys.rw.data[MiB] != 0xAB || h.sys.rw.data[MiB+512] != 0 {
		t.Error("contents")
	}
}

func TestRepairOfAHealthyArea(t *testing.T) {
	h := repairHarness(t, 6*MiB)
	code := h.run("repair", "disk1", "-confirm", "disk1", "-range", "1048576:2097152", "-range", "3145728:4194304")
	h.expect(t, code, 0, []string{"Checked                 2.1 MB of 2.1 MB", "GOOD", "no unreadable sectors found"}, nil)
	if len(h.sys.rw.writes) != 0 {
		t.Errorf("writes %v", h.sys.rw.writes)
	}
}

func TestRepairStuckSectorsAndTooMany(t *testing.T) {
	h := repairHarness(t, 2*MiB)
	h.sys.rw.stuck[2*MiB] = true
	h.expect(t, h.run("repair", "disk1", "-confirm", "disk1"), 3, []string{"unrepaired", "BAD", "1 place still unreadable"}, nil)

	var bad []int64
	for s := int64(0); s < 1001*4096; s += 4096 {
		bad = append(bad, s)
	}
	h = repairHarness(t, bad...)
	h.expect(t, h.run("repair", "disk1", "-confirm", "disk1"), 1, []string{"Rewritten               1000", "… and 990 more"},
		[]string{"Error: too many unreadable sectors: more than 1000 places – make a rescue copy instead"})
}

func TestRepairAsksFirst(t *testing.T) {
	h := repairHarness(t, MiB).interactive("disk1\n")
	h.expect(t, h.run("repair", "disk1"), 0, []string{"Type disk1 to start:", "Rewritten               1"}, nil)

	h = repairHarness(t, MiB).interactive("yes\n")
	h.expect(t, h.run("repair", "disk1"), 0, []string{"Nothing was changed."}, nil)
	if len(h.sys.volumeCalls) != 0 || len(h.sys.rw.writes) != 0 {
		t.Error("touched the disk without a confirmation")
	}
	h = repairHarness(t, MiB)
	h.expect(t, h.run("repair", "disk1"), 1, nil, []string{"confirm it with -confirm disk1"})
	h = repairHarness(t, MiB)
	h.expect(t, h.run("repair", "disk1", "-confirm", "disk0"), 1, nil, []string{"confirm it with -confirm disk1"})
	if len(h.sys.volumeCalls) != 0 {
		t.Error("unmounted without a confirmation")
	}
}

func TestRepairRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(h *harness)
		args []string
		code int
		err  string
	}{
		{"system disk", func(h *harness) { h.sys.location.Disks = []string{"disk1"} }, nil, 1, "disk1 holds the running system"},
		{"no location", func(h *harness) { h.sys.locationErr = errors.New("statfs failed") }, nil, 1, "finding the system disk: statfs failed"},
		{"not root", func(h *harness) { h.app.Euid = 501 }, nil, 1, "sudo smartdisk repair disk1"},
		{"unknown disk", nil, []string{"repair", "disk9", "-confirm", "disk9"}, 1, "disk disk9 not found"},
		{"no disk", nil, []string{"repair"}, 2, "Usage: sudo smartdisk repair"},
		{"bad range", nil, []string{"repair", "disk1", "-range", "5"}, 2, `"5" is not START:END in bytes`},
		{"outside", nil, []string{"repair", "disk1", "-confirm", "disk1", "-range", "0:99999999999"}, 1, "outside the disk"},
		{"busy", func(h *harness) { h.sys.unmountErr = errors.New("busy") }, nil, 1, "disk1 could not be unmounted"},
		{"permission", func(h *harness) { h.sys.rwErr = syscall.EPERM }, nil, 1, "Full Disk Access"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := repairHarness(t, MiB)
			if c.mod != nil {
				c.mod(h)
			}
			args := c.args
			if args == nil {
				args = []string{"repair", "disk1", "-confirm", "disk1"}
			}
			h.expect(t, h.run(args...), c.code, nil, []string{c.err})
			if len(h.sys.rw.writes) != 0 {
				t.Errorf("wrote %v", h.sys.rw.writes)
			}
		})
	}
}

func TestRepairStops(t *testing.T) {
	h := repairHarness(t, MiB)
	h.expect(t, h.runCancelled("repair", "disk1", "-confirm", "disk1"), 130, []string{"Stopped.", "stopped before the end"}, nil)
	// Counters that cannot be read are left out.
	h = repairHarness(t)
	h.sys.reads["disk1"] = nil
	h.sys.readErr["disk1"] = errors.New("no SMART")
	h.expect(t, h.run("repair", "disk1", "-confirm", "disk1"), 0, nil, nil)
	if strings.Contains(h.out(), "Pending sectors") {
		t.Errorf("counters shown:\n%s", h.out())
	}
}

func TestJSONRepair(t *testing.T) {
	h := repairHarness(t, MiB+512, 5*MiB)
	h.sys.rw.stuck[5*MiB] = true
	if code := h.run("repair", "--json", "disk1", "-confirm", "disk1"); code != 3 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	ev := events(t, h)
	if ev[0].Type != "step" || ev[0].Message != "Unmounting disk1 …" {
		t.Errorf("first %+v", ev[0])
	}
	var progress []api.Event
	for _, e := range ev {
		if e.Type == "progress" {
			progress = append(progress, e)
		}
	}
	if len(progress) == 0 || progress[0].Phase != "repair" || progress[len(progress)-1].Percent != 100 ||
		progress[len(progress)-1].Repaired != 1 || progress[len(progress)-1].Unrepaired != 1 {
		t.Errorf("progress %+v", progress)
	}
	r := last(t, ev).Repair
	if r == nil || r.Repaired != 1 || r.Unrepaired != 1 || r.SpotsTotal != 2 || r.Level != "BAD" || r.Error != "" ||
		*r.PendingBefore != 8 || *r.PendingAfter != 0 || r.CheckedBytes != 8*MiB {
		t.Fatalf("result %+v", r)
	}
	if s := r.Spots[0]; s.Offset != MiB || s.Bytes != 4096 || s.Outcome != "repaired" || s.Zeroed != 1 {
		t.Errorf("spot %+v", s)
	}
}

func TestJSONRepairErrors(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(h *harness)
		args []string
		code int
		err  string
	}{
		{"usage", nil, []string{"repair", "--json"}, 2, "usage: smartdisk repair --json"},
		{"unknown disk", nil, []string{"repair", "--json", "disk9", "-confirm", "disk9"}, 1, "disk9"},
		{"not root", func(h *harness) { h.app.Euid = 501 }, nil, 1, "administrator rights"},
		{"no confirmation", nil, []string{"repair", "--json", "disk1"}, 1, "-confirm disk1"},
		{"busy", func(h *harness) { h.sys.unmountErr = errors.New("busy") }, nil, 1, "could not be unmounted"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := repairHarness(t, MiB)
			if c.mod != nil {
				c.mod(h)
			}
			args := c.args
			if args == nil {
				args = []string{"repair", "--json", "disk1", "-confirm", "disk1"}
			}
			code := h.run(args...)
			if e := last(t, events(t, h)); code != c.code || e.Type != "error" || !strings.Contains(e.Error, c.err) {
				t.Errorf("exit %d, %+v", code, e)
			}
		})
	}
	// Stopping early keeps the result and says why.
	var bad []int64
	for s := int64(0); s < 1001*4096; s += 4096 {
		bad = append(bad, s)
	}
	h := repairHarness(t, bad...)
	code := h.run("repair", "--json", "disk1", "-confirm", "disk1")
	r := last(t, events(t, h)).Repair
	if code != 1 || r == nil || !strings.Contains(r.Error, "too many") || len(r.Spots) != 1000 || r.SpotsTotal != 1000 {
		t.Errorf("exit %d, %+v", code, r)
	}
}

func TestRepairWriteFailures(t *testing.T) {
	h := repairHarness(t, MiB)
	h.sys.rw.werr = errors.New("write protected")
	h.expect(t, h.run("repair", "disk1", "-confirm", "disk1"), 3, []string{"unrepaired – write failed: write protected"}, nil)
	h = repairHarness(t, MiB)
	h.sys.rw.werr = errors.New("write protected")
	h.run("repair", "--json", "disk1", "-confirm", "disk1")
	if r := last(t, events(t, h)).Repair; r == nil || r.Spots[0].Error != "write protected" || r.Spots[0].Outcome != "unrepaired" {
		t.Errorf("%+v", r)
	}
}
