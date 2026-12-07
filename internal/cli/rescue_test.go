// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/rescue"
)

// rescueHarness: a 16 MiB SSD (disk0) as root, a destination folder on
// another disk with plenty of space.
func rescueHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t).root()
	rawSSD(h, 16*MiB)
	h.sys.location = cli.Location{Disks: []string{"disk9"}, Free: 1 << 40}
	dir, err := filepath.EvalSymlinks(t.TempDir()) // /var → /private/var, as the rescue reports it
	if err != nil {
		t.Fatal(err)
	}
	return h, filepath.Join(dir, "disk0.img")
}

func readMapFile(t *testing.T, path string, size int64) *rescue.Map {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m, err := rescue.ReadMap(f, size)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestRescueCopiesTheDisk(t *testing.T) {
	h, img := rescueHarness(t)
	copy(h.sys.raw.data(), bytes.Repeat([]byte("smartdisk"), 1000))
	h.expect(t, h.run("rescue", "disk0", img), 0, []string{
		"Rescue disk0 · APPLE SSD AP0512Z · 16.8 MB", "Only reads disk0",
		"Rescued                 16.8 MB of 16.8 MB (100.0 %)", "Unreadable              0 B",
		"Image                   " + img, "Map                     " + img + ".map",
		"● GOOD  everything was rescued"}, []string{"Unmounting disk0 …", "Mounting disk0 again …"})
	got, err := os.ReadFile(img)
	if err != nil || !bytes.Equal(got, h.sys.raw.data()) {
		t.Fatalf("image differs from the disk (%v)", err)
	}
	m := readMapFile(t, img+".map", 16*MiB)
	if len(m.Areas) != 1 || m.Areas[0].Status != rescue.Done {
		t.Errorf("map %+v", m)
	}
	if strings.Join(h.sys.volumeCalls, ",") != "unmount disk0,mount disk0" || !h.sys.raw.closed {
		t.Errorf("volumes %v, closed %v", h.sys.volumeCalls, h.sys.raw.closed)
	}
	if _, err := os.Stat(img + ".map.tmp"); !errors.Is(err, os.ErrNotExist) {
		t.Error("temporary map left behind")
	}
}

func TestRescueIsolatesUnreadableSectors(t *testing.T) {
	h, img := rescueHarness(t)
	h.sys.raw.fail[8*MiB] = errors.New("input/output error")
	h.expect(t, h.run("rescue", "disk0", img, "-retries", "2"), 3, []string{
		"Unreadable              4.1 KB", "at 8.4 MB (byte 8,388,608): 4.1 KB",
		"● BAD  4.1 KB could not be read – those sectors are zeros in the image"}, nil)
	m := readMapFile(t, img+".map", 16*MiB)
	if bad := m.Find(rescue.Bad); len(bad) != 1 || bad[0].Pos != 8*MiB || bad[0].Size != 4096 {
		t.Errorf("bad areas %+v", bad)
	}
}

func TestRescueContinues(t *testing.T) {
	h, img := rescueHarness(t)
	// An earlier run rescued the first half.
	if err := os.WriteFile(img, make([]byte, 16*MiB), 0o644); err != nil {
		t.Fatal(err)
	}
	m := rescue.NewMap(16 * MiB)
	m.Set(0, 8*MiB, rescue.Done)
	m.Pos = 8 * MiB
	var b bytes.Buffer
	_ = m.Write(&b, "test")
	if err := os.WriteFile(img+".map", b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	h.expect(t, h.run("rescue", "disk0", img), 0, []string{"Continuing: 8.4 MB of 16.8 MB rescued so far.",
		"● GOOD  everything was rescued"}, nil)
	if n := h.sys.raw.reads; n != 8 { // only the second half, in 1 MiB blocks
		t.Errorf("%d reads, want 8", n)
	}
}

func TestRescueStopsAndSaysHowToContinue(t *testing.T) {
	h, img := rescueHarness(t)
	h.expect(t, h.runCancelled("rescue", "disk0", img), 130, []string{"Stopped – run the same command again to continue.",
		"● UNKNOWN  not finished – run the same command again to continue"}, nil)
	if m := readMapFile(t, img+".map", 16*MiB); m.Total(rescue.Untried) != 16*MiB {
		t.Errorf("map %+v", m)
	}
}

func TestRescueRefusesUnsafeDestinations(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(h *harness, img string)
		want  string
	}{
		{"same disk", func(h *harness, _ string) { h.sys.location.Disks = []string{"disk0"} }, "is on disk0 itself – the image must go to another disk"},
		{"no space", func(h *harness, _ string) { h.sys.location.Free = MiB }, "not enough free space for the image: it needs 16.8 MB, 1.0 MB is free"},
		{"location", func(h *harness, _ string) { h.sys.locationErr = errors.New("statfs failed") }, "statfs failed"},
		{"image exists", func(_ *harness, img string) { _ = os.WriteFile(img, nil, 0o644) }, "already exists – choose a new name, or delete it to start over"},
		{"map alone", func(_ *harness, img string) { _ = os.WriteFile(img+".map", nil, 0o644) }, "exists, but its image"},
		{"wrong image", func(_ *harness, img string) {
			_ = os.WriteFile(img, []byte("x"), 0o644)
			_ = os.WriteFile(img+".map", nil, 0o644)
		}, "is not an image of disk0"},
		{"broken map", func(_ *harness, img string) {
			_ = os.WriteFile(img, make([]byte, 16*MiB), 0o644)
			_ = os.WriteFile(img+".map", []byte("0x0 ?\n0x0 0x10 +\n"), 0o644)
		}, "is it the map of another disk?"},
		{"image is a link", func(_ *harness, img string) {
			_ = os.WriteFile(img+".target", make([]byte, 16*MiB), 0o644)
			_ = os.Symlink(img+".target", img)
			_ = os.WriteFile(img+".map", nil, 0o644)
		}, "is not an image of disk0"},
		{"map not writable", func(_ *harness, img string) {
			_ = os.Mkdir(img+".map.tmp", 0o755)
			_ = os.WriteFile(filepath.Join(img+".map.tmp", "x"), nil, 0o644)
		}, "saving the map"},
		{"image hard link", func(_ *harness, img string) {
			other := filepath.Join(filepath.Dir(img), "elsewhere")
			_ = os.WriteFile(other, make([]byte, 16*MiB), 0o644)
			_ = os.Link(other, img)
			_ = os.WriteFile(img+".map", nil, 0o644)
		}, "is not a plain file"},
		{"unmount", func(h *harness, _ string) { h.sys.unmountErr = errors.New("busy") }, "disk0 could not be unmounted – quit the apps that use it"},
		{"raw", func(h *harness, _ string) {
			h.sys.rawErr = &os.PathError{Op: "open", Path: "/dev/rdisk0", Err: syscall.EPERM}
		}, "Full Disk Access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, img := rescueHarness(t)
			tc.setup(h, img)
			h.expect(t, h.run("rescue", "disk0", img), 1, nil, []string{tc.want})
			if tc.name == "map not writable" {
				if _, err := os.Stat(img); !errors.Is(err, os.ErrNotExist) {
					t.Error("half-created image left behind")
				}
			}
		})
	}
	h, _ := rescueHarness(t)
	h.expect(t, h.run("rescue", "disk0", "/nonexistent/folder/disk0.img"), 1, nil, []string{"the folder for the image does not exist"})
	h, img := rescueHarness(t)
	h.expect(t, h.run("rescue", "disk77", img), 1, nil, []string{"disk disk77 not found"})
}

func TestRescueUsage(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("rescue", "disk0", "x.img"), 1, nil, []string{"The rescue needs root privileges for raw device access:\n  sudo smartdisk rescue disk0 x.img"})
	for _, args := range [][]string{{"rescue"}, {"rescue", "disk0"}, {"rescue", "disk0", "x.img", "-retries", "-1"}, {"rescue", "-nope"}} {
		h = newHarness(t).root()
		h.expect(t, h.run(args...), 2, nil, nil)
	}
	h = newHarness(t)
	h.run("--help")
	if !strings.Contains(h.err(), "sudo smartdisk rescue <disk> <image file>") {
		t.Error("rescue missing from the help")
	}
}

func TestRescueOwnership(t *testing.T) {
	me := strconv.Itoa(os.Getuid())
	h, img := rescueHarness(t)
	h.app.Getenv = func(k string) string {
		return map[string]string{"SUDO_UID": me, "SUDO_GID": strconv.Itoa(os.Getgid())}[k]
	}
	h.expect(t, h.run("rescue", "disk0", img), 0, nil, nil)

	h, img = rescueHarness(t)
	h.app.Getenv = func(k string) string { return map[string]string{"SUDO_UID": "nobody"}[k] }
	h.expect(t, h.run("rescue", "disk0", img), 1, nil, []string{`invalid owner "nobody"`})

	h, img = rescueHarness(t)
	h.app.Getenv = func(k string) string { return map[string]string{"SUDO_UID": "4000000"}[k] }
	h.expect(t, h.run("rescue", "disk0", img), 1, nil, []string{"unknown owner 4000000"})
}

func jsonEvents(t *testing.T, out string) []map[string]any {
	t.Helper()
	var events []map[string]any
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		var e map[string]any
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatalf("not JSON: %s", sc.Text())
		}
		events = append(events, e)
	}
	return events
}

func TestRescueJSON(t *testing.T) {
	h, img := rescueHarness(t)
	h.sys.raw.fail[3*MiB] = errors.New("input/output error")
	code := h.run("rescue", "--json", "disk0", img, "-owner", strconv.Itoa(os.Getuid()), "-retries", "0")
	if code != 3 {
		t.Fatalf("exit %d: %s %s", code, h.out(), h.err())
	}
	events := jsonEvents(t, h.stdout.String())
	if events[0]["type"] != "step" || events[0]["message"] != "Unmounting disk0 …" {
		t.Errorf("first event %v", events[0])
	}
	phases := map[string]bool{}
	for _, e := range events {
		if e["type"] == "progress" {
			phases[e["phase"].(string)] = true
			if m, _ := e["map"].(string); len(m) != api.MapCells {
				t.Errorf("progress map %q", m)
			}
		}
	}
	if !phases["copy"] || !phases["scrape"] {
		t.Errorf("phases %v", phases)
	}
	last := events[len(events)-1]
	r := last["rescue"].(map[string]any)
	if last["type"] != "result" || r["image"] != img || r["map"] != img+".map" || r["bad_bytes"] != 4096.0 ||
		r["rescued_bytes"] != float64(16*MiB-4096) || r["complete"] != true || r["level"] != "BAD" || r["resumed"] != false {
		t.Errorf("result %v", r)
	}
	if areas := r["bad_areas"].([]any); len(areas) != 1 || areas[0].(map[string]any)["offset"] != float64(3*MiB) {
		t.Errorf("bad areas %v", r["bad_areas"])
	}

	for _, tc := range []struct {
		args []string
		root bool
		want string
		code int
	}{
		{[]string{"rescue", "--json", "disk0"}, true, "usage: smartdisk rescue --json", 2},
		{[]string{"rescue", "--json", "disk0", "x", "-retries", "500"}, true, "usage", 2},
		{[]string{"rescue", "--json", "disk77", "x"}, true, "not found", 1},
		{[]string{"rescue", "--json", "disk0", "x"}, false, "administrator rights", 1},
		{[]string{"rescue", "--json", "disk0", filepath.Join(t.TempDir(), "y.img"), "-owner", "-5"}, true, "invalid owner", 1},
	} {
		h, _ := rescueHarness(t)
		if !tc.root {
			h.app.Euid = 501
		}
		if code := h.run(tc.args...); code != tc.code || !strings.Contains(h.out(), tc.want) {
			t.Errorf("%v: exit %d, %s", tc.args, code, h.out())
		}
	}

	// Stopped: a result with interrupted set, exit 130.
	h, img = rescueHarness(t)
	if code := h.runCancelled("rescue", "--json", "disk0", img); code != 130 || !strings.Contains(h.out(), `"interrupted":true`) {
		t.Errorf("canceled: exit %d, %s", code, h.out())
	}
	// Destination problems are error events.
	h, img = rescueHarness(t)
	h.sys.location.Disks = []string{"disk0"}
	if code := h.run("rescue", "--json", "disk0", img); code != 1 || !strings.Contains(h.out(), `"type":"error"`) {
		t.Errorf("same disk: exit %d, %s", code, h.out())
	}
	h, img = rescueHarness(t)
	h.sys.unmountErr = errors.New("busy")
	if code := h.run("rescue", "--json", "disk0", img); code != 1 || !strings.Contains(h.out(), "could not be unmounted") {
		t.Errorf("unmount: exit %d, %s", code, h.out())
	}
}

// The destination goes away in the middle: the run ends with the error,
// after reporting what it rescued.
func TestRescueSaveFailsMidway(t *testing.T) {
	for _, tc := range []struct {
		name    string
		breakIt func(img string)
	}{
		{"folder gone", func(img string) { _ = os.RemoveAll(filepath.Dir(img)) }},
		{"map replaced", func(img string) { _ = os.Remove(img + ".map"); _ = os.Mkdir(img+".map", 0o755) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, img := rescueHarness(t)
			h.sys.raw.slow[4*MiB] = time.Nanosecond
			h.sys.raw.advance = func(time.Duration) { tc.breakIt(img) }
			h.expect(t, h.run("rescue", "disk0", img), 1, []string{"Rescued"}, []string{"Error: saving the map"})

			h, img = rescueHarness(t)
			h.sys.raw.slow[4*MiB] = time.Nanosecond
			h.sys.raw.advance = func(time.Duration) { tc.breakIt(img) }
			code := h.run("rescue", "--json", "disk0", img)
			events := jsonEvents(t, h.stdout.String())
			if code != 1 || events[len(events)-2]["type"] != "result" || events[len(events)-1]["type"] != "error" {
				t.Errorf("exit %d: %s", code, h.out())
			}
		})
	}
}

// A link someone placed where the temporary map goes is replaced, not
// written through.
func TestRescueNeverWritesThroughLinks(t *testing.T) {
	for _, link := range []func(oldname, newname string) error{os.Link, os.Symlink} {
		h, img := rescueHarness(t)
		victim := filepath.Join(filepath.Dir(img), "victim")
		if err := os.WriteFile(victim, []byte("keep me"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := link(victim, img+".map.tmp"); err != nil {
			t.Fatal(err)
		}
		h.expect(t, h.run("rescue", "disk0", img), 0, nil, nil)
		if got, _ := os.ReadFile(victim); string(got) != "keep me" {
			t.Errorf("victim changed: %q", got)
		}
		if fi, err := os.Stat(img); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("image mode %v (%v)", fi.Mode(), err)
		}
	}
}

func TestRescueOwnerGroupFallback(t *testing.T) {
	me := strconv.Itoa(os.Getuid())
	h, img := rescueHarness(t)
	h.app.Getenv = func(k string) string { return map[string]string{"SUDO_UID": me, "SUDO_GID": "staff"}[k] }
	h.expect(t, h.run("rescue", "disk0", img), 0, nil, nil) // the group comes from the user database
}
