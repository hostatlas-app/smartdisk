// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/disk"
)

// benchable gives disk0 a 16 MiB surface and a volume "Work" with free space.
func benchable(h *harness, free int64) *harness {
	rawSSD(h, 16*MiB)
	h.sys.volumes = map[string][]disk.Volume{"disk0": {{ID: "disk0s1", Name: "Work", MountPoint: "/Volumes/Work"}}}
	h.sys.location = cli.Location{Free: free}
	return h
}

func TestBench(t *testing.T) {
	h := benchable(newHarness(t).root(), 256*MiB)
	h.app.StderrTTY = true
	h.expect(t, h.run("bench", "disk0", "-seconds", "1"), 0, []string{
		"Benchmark disk0 · APPLE SSD AP0512Z · 16.8 MB",
		"Sequential read", "Random read 4K", "IOPS  avg", "Sequential write", "Random write 4K",
		"Write tests             in a 67.1 MB test file on “Work”, removed afterwards",
	}, []string{"Sequential read: "})
	if h.sys.scratch == nil || !h.sys.scratch.closed || len(h.sys.scratch.writes) == 0 {
		t.Error("test file not written or not removed")
	}
	if strings.Contains(h.out(), "Connection") {
		t.Error("connection note for an internal disk")
	}
}

func TestBenchWritePlace(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *harness)
		want  string
	}{
		{"no-write", func(*harness) {}, "Write tests             not run (-no-write)"},
		{"no volume", func(h *harness) { h.sys.volumes = nil }, "no mounted volume on the disk"},
		{"system volume only", func(h *harness) {
			h.sys.volumes["disk0"] = []disk.Volume{{Name: "Macintosh HD", MountPoint: "/", Roles: []string{"System"}}, {Name: "Spare"}}
		}, "no mounted volume on the disk"},
		{"location fails", func(h *harness) { h.sys.locationErr = errors.New("statfs failed") }, "no mounted volume on the disk"},
		{"full", func(h *harness) { h.sys.location.Free = 100 * MiB }, "not enough free space on “Work” for a test file"},
		{"most free", func(h *harness) {
			h.sys.volumes["disk0"] = append(h.sys.volumes["disk0"], disk.Volume{Name: "Big", MountPoint: "/Volumes/Big"})
			h.sys.locations = map[string]cli.Location{"/Volumes/Big": {Free: 300 * MiB}}
		}, "test file on “Big”"},
		{"capped at 1 GiB", func(h *harness) { h.sys.location.Free = 100 << 30 }, "in a 1.1 GB test file"},
		{"create fails", func(h *harness) { h.sys.scratchErr = os.ErrPermission }, "the test file could not be created: permission denied"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := benchable(newHarness(t).root(), 256*MiB)
			c.setup(h)
			args := []string{"bench", "disk0", "-seconds", "1"}
			if c.name == "no-write" {
				args = append(args, "-no-write")
			}
			if c.name == "capped at 1 GiB" {
				h.sys.scratchErr = errors.New("skip") // do not allocate 1 GiB; the size is printed either way
				c.want = "the test file could not be created: skip"
			}
			h.run(args...)
			if !strings.Contains(h.out(), c.want) {
				t.Errorf("lacks %q:\n%s", c.want, h.out())
			}
		})
	}
}

func TestBenchProblems(t *testing.T) {
	// A read error stops that test.
	h := benchable(newHarness(t).root(), 256*MiB)
	h.sys.raw.fail[0] = errors.New("input/output error")
	h.expect(t, h.run("bench", "disk0", "-seconds", "1", "-no-write"), 1, []string{"stopped: input/output error"}, nil)

	// The test file cannot be removed.
	h = benchable(newHarness(t).root(), 256*MiB)
	removeFails(h)
	h.expect(t, h.run("bench", "disk0", "-seconds", "1"), 0, []string{"Note                    removing the test file: busy"}, nil)

	h = benchable(newHarness(t).root(), 256*MiB)
	h.sys.rawErr = os.ErrPermission
	h.expect(t, h.run("bench", "disk0"), 1, nil, []string{"Full Disk Access"})
	h = benchable(newHarness(t).root(), 256*MiB)
	h.sys.disks[0].Size = 4096
	h.expect(t, h.run("bench", "disk0"), 1, nil, []string{"disk too small"})

	h = benchable(newHarness(t).root(), 256*MiB)
	h.expect(t, h.runCancelled("bench", "disk0"), 130, []string{"Stopped – the result only covers the tests that ran."}, nil)

	h = newHarness(t)
	h.expect(t, h.run("bench", "disk0"), 1, nil, []string{"sudo smartdisk bench disk0"})
	for _, args := range [][]string{{"bench"}, {"bench", "-x"}, {"bench", "disk0", "-seconds", "0"}, {"bench", "disk0", "-seconds", "61"}, {"bench", "disk0", "disk1"}} {
		h = newHarness(t).root()
		h.expect(t, h.run(args...), 2, nil, nil)
	}
	h = newHarness(t).root()
	h.expect(t, h.run("bench", "disk9"), 1, nil, []string{"not found"})
	h = newHarness(t).root().interactive("q\n")
	h.expect(t, h.run("bench"), 0, nil, nil)
}

// removeFails makes closing (removing) the test file fail.
func removeFails(h *harness) {
	h.sys.onScratch = func(d interface{ setCloseErr(error) }) { d.setCloseErr(errors.New("busy")) }
}

func TestBenchUSBConnection(t *testing.T) {
	h := benchable(newHarness(t).root(), 256*MiB)
	el := *elementsDisk
	el.Size = 16 * MiB
	h.sys.disks[2] = &el
	h.sys.volumes["disk12"] = h.sys.volumes["disk0"]
	h.expect(t, h.run("bench", "disk12", "-seconds", "1", "-no-write"), 0,
		[]string{"Connection              about as fast as the USB 5 Gbit/s connection allows"}, nil)
	if h.sys.sessions != 0 {
		t.Error("the disk was ejected")
	}
}

func TestJSONBench(t *testing.T) {
	h := benchable(newHarness(t).root(), 256*MiB)
	if code := h.run("bench", "--json", "disk0", "-seconds", "1"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	ev := events(t, h)
	phases := map[string]bool{}
	for _, e := range ev[:len(ev)-1] {
		phases[e.Phase] = true
		if e.Samples != 4 || e.Percent > 100 {
			t.Fatalf("progress %+v", e)
		}
	}
	if len(phases) != 4 {
		t.Errorf("phases %v", phases)
	}
	b := last(t, ev).Bench
	if b == nil || len(b.Tests) != 4 || b.WriteVolume != "Work" || b.WriteBytes != 64*MiB || b.Tests[1].IOPS <= 0 ||
		b.Tests[0].Title != "Sequential read" || b.Tests[0].Seconds < 1 {
		t.Fatalf("bench %+v", b)
	}

	h = benchable(newHarness(t).root(), 256*MiB)
	h.sys.raw.fail[0] = errors.New("input/output error")
	h.run("bench", "--json", "disk0", "-seconds", "1", "-no-write")
	if b := last(t, events(t, h)).Bench; b.Tests[0].Error == "" || b.WriteSkipped != "not run (-no-write)" {
		t.Errorf("bench %+v", b)
	}

	h = benchable(newHarness(t).root(), 256*MiB)
	removeFails(h)
	h.run("bench", "--json", "disk0", "-seconds", "1")
	if ev := events(t, h); !strings.Contains(ev[len(ev)-2].Message, "removing the test file") {
		t.Errorf("events %+v", ev[len(ev)-2])
	}

	h = benchable(newHarness(t).root(), 256*MiB)
	h.sys.rawErr = os.ErrPermission
	if code := h.run("bench", "--json", "disk0"); code != 1 || !strings.Contains(last(t, events(t, h)).Error, "Full Disk Access") {
		t.Errorf("exit %d", code)
	}
	h = newHarness(t)
	if code := h.run("bench", "--json", "disk0"); code != 1 || !strings.Contains(last(t, events(t, h)).Error, "administrator rights") {
		t.Errorf("exit %d", code)
	}
	for _, args := range [][]string{{"bench", "--json", "disk0", "-seconds", "99"}, {"bench", "--json", "-x"}, {"bench", "--json"}} {
		h = newHarness(t).root()
		if code := h.run(args...); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}
