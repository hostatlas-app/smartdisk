// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// events decodes a newline-delimited event stream.
func events(t *testing.T, h *harness) []api.Event {
	t.Helper()
	var out []api.Event
	for _, line := range strings.Split(strings.TrimSpace(h.stdout.String()), "\n") {
		var e api.Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("not an event: %q (%v)", line, err)
		}
		out = append(out, e)
	}
	return out
}

func last(t *testing.T, ev []api.Event) api.Event {
	t.Helper()
	if len(ev) == 0 {
		t.Fatal("no events")
	}
	return ev[len(ev)-1]
}

func TestJSONList(t *testing.T) {
	h := newHarness(t)
	if code := h.run("list", "--json"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.err())
	}
	var l api.DiskList
	if err := json.Unmarshal(h.stdout.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	if l.Schema != 1 || len(l.Disks) != 4 || l.Disks[2].USB == nil || !l.Disks[2].USB.SMARTOverUSB ||
		l.Disks[3].USB.SMARTOverUSB || !strings.Contains(l.Disks[3].USB.Unsupported, "ASM2362") {
		t.Errorf("%+v", l)
	}
	if h.stderr.Len() != 0 {
		t.Errorf("stderr %q", h.err())
	}

	h = newHarness(t)
	h.sys.disks = nil
	if code := h.run("ls", "-json"); code != 1 || !strings.Contains(h.out(), `"error": "diskutil failed"`) {
		t.Errorf("exit %d: %s", code, h.out())
	}
	h = newHarness(t)
	if code := h.run("list", "--json", "disk0"); code != 2 {
		t.Errorf("exit %d", code)
	}
}

func TestJSONInfo(t *testing.T) {
	h := newHarness(t).interactive("") // never prompts, even on a terminal
	if code := h.run("info", "--json"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var l api.ReportList
	if err := json.Unmarshal(h.stdout.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	if len(l.Reports) != 4 || l.Reports[0].Model != "APPLE SSD AP0512Z" || !l.Reports[0].HasSMART ||
		l.Reports[2].HasSMART || l.Reports[2].Error == "" || l.Reports[1].Values.PowerOnHours == nil {
		t.Errorf("%+v", l.Reports)
	}
	if len(h.cloud.uploads) != 0 || strings.Contains(h.out(), "Upload") {
		t.Error("JSON mode asked about the upload")
	}

	h = newHarness(t)
	bad := nvmeData(t)
	bad.SmartStatus = &smart.Status{Passed: false}
	h.sys.data["disk0"] = bad
	if code := h.run("info", "disk0", "--json"); code != 3 {
		t.Errorf("BAD exit %d", code)
	}
	h = newHarness(t)
	if code := h.run("info", "--json", "disk9"); code != 1 || !strings.Contains(h.out(), "not found") {
		t.Errorf("exit %d: %s", code, h.out())
	}
	h = newHarness(t)
	if code := h.run("info", "--json", "-x"); code != 2 {
		t.Errorf("exit %d", code)
	}
	// "--" ends the flags: --json after it is a disk name, not JSON mode.
	h = newHarness(t)
	h.run("info", "--", "--json")
	if strings.HasPrefix(h.stdout.String(), "{") {
		t.Error("--json after -- switched to JSON mode")
	}
}

func TestJSONUSB(t *testing.T) {
	h := newHarness(t).root()
	if code := h.run("usb", "--json", "disk12"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	ev := events(t, h)
	var steps []string
	for _, e := range ev[:len(ev)-1] {
		if e.Type != "step" {
			t.Errorf("unexpected %+v", e)
		}
		steps = append(steps, e.Message)
	}
	joined := strings.Join(steps, " | ")
	for _, want := range []string{"Ejecting disk12", "Reading identify data", "Reading SMART data", "Reading device statistics"} {
		if !strings.Contains(joined, want) {
			t.Errorf("steps lack %q: %s", want, joined)
		}
	}
	r := last(t, ev)
	if r.Type != "result" || r.Report == nil || r.Report.Source != cli.SourceUSB || r.Report.Values.CrossCheck == nil {
		t.Errorf("result %+v", r)
	}

	cases := []struct {
		name string
		mod  func(h *harness)
		args []string
		want string
		code int
	}{
		{"not root", func(h *harness) { h.app.Euid = 501 }, []string{"disk12"}, "administrator rights", 1},
		{"internal disk", nil, []string{"disk0"}, "not a USB disk", 1},
		{"unsupported bridge", nil, []string{"disk4"}, "USB-to-NVMe adapter", 1},
		{"session fails", func(h *harness) { h.sys.usbErr = errors.New("eject failed") }, []string{"disk12"}, "eject failed", 1},
		{"no disk", nil, nil, "usage", 2},
		{"unknown disk", nil, []string{"disk9"}, "not found", 1},
		{"bad flag", nil, []string{"-x"}, "usage", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t).root()
			if c.mod != nil {
				c.mod(h)
			}
			code := h.run(append([]string{"usb", "--json"}, c.args...)...)
			e := last(t, events(t, h))
			if code != c.code || e.Type != "error" || !strings.Contains(e.Error, c.want) {
				t.Errorf("exit %d, %+v", code, e)
			}
		})
	}
}

func TestJSONReadTest(t *testing.T) {
	h := newHarness(t).root()
	rawSSD(h, 16*MiB)
	h.sys.disks[0].SolidState = ptr(false)
	if code := h.run("test", "--json", "disk0", "-samples", "3", "-chunk", "1", "-seq", "0"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	ev := events(t, h)
	samples := 0
	for _, e := range ev {
		if e.Type == "progress" && e.Phase == "samples" {
			samples++
			if e.BytesPerSecond <= 0 {
				t.Errorf("sample %d without its speed", e.Sample)
			}
		}
	}
	if samples != 3 {
		t.Errorf("%d sample events", samples)
	}
	r := last(t, ev)
	if r.Type != "result" || r.ReadTest == nil || r.ReadTest.Level != "GOOD" || len(r.ReadTest.Rates) != 3 || !r.ReadTest.DipsEvaluated {
		t.Errorf("result %+v", r.ReadTest)
	}

	// Full scan: throttled progress, but the result always comes.
	h = newHarness(t).root()
	rawSSD(h, 64*MiB)
	h.step = time.Millisecond
	if code := h.run("test", "-full", "--json", "disk0"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	ev = events(t, h)
	if n := len(ev); n > 8 { // 16 reads × ≥ 2 ms each, one event per 250 ms at most
		t.Errorf("%d events – progress not throttled", n)
	}
	if r := last(t, ev); r.ReadTest == nil || r.ReadTest.Mode != "full" {
		t.Errorf("result %+v", r)
	}

	// Errors make it BAD (exit 3); interrupted runs exit 130.
	h = newHarness(t).root()
	rawSSD(h, 8*MiB)
	h.sys.raw.fail[0] = errors.New("input/output error")
	if code := h.run("test", "--json", "disk0", "-full"); code != 3 {
		t.Errorf("BAD exit %d", code)
	}
	h = newHarness(t).root()
	rawSSD(h, 8*MiB)
	if code := h.runCancelled("test", "--json", "disk0", "-full"); code != 130 || !last(t, events(t, h)).ReadTest.Interrupted {
		t.Errorf("interrupted exit %d", code)
	}

	cases := []struct {
		name string
		mod  func(h *harness)
		args []string
		want string
		code int
	}{
		{"not root", func(h *harness) { h.app.Euid = 501 }, []string{"disk0"}, "administrator rights", 1},
		{"no Full Disk Access", func(h *harness) { h.sys.rawErr = errPerm }, []string{"disk0"}, "Full Disk Access", 1},
		{"invalid parameters", nil, []string{"disk0", "-samples", "1"}, "invalid parameters", 2},
		{"bad flag", nil, []string{"-x"}, "usage", 2},
		{"no disk", nil, nil, "usage", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t).root()
			rawSSD(h, 8*MiB)
			if c.mod != nil {
				c.mod(h)
			}
			code := h.run(append([]string{"test", "--json"}, c.args...)...)
			e := last(t, events(t, h))
			if code != c.code || e.Type != "error" || !strings.Contains(e.Error, c.want) {
				t.Errorf("exit %d, %+v", code, e)
			}
		})
	}
}

func TestJSONSelftest(t *testing.T) {
	cli.SelfTestPoll = 1
	base := elementsData(t)
	passed := []smart.SelfTest{{Type: smart.Text{String: "Short offline"}, Status: smart.SelfTestStatus{String: "Completed without error", Passed: ptr(true)}, LifetimeHours: 4506}}
	failed := []smart.SelfTest{{Type: smart.Text{String: "Short offline"}, Status: smart.SelfTestStatus{String: "Completed: read failure", Passed: ptr(false)}, LifetimeHours: 4506}}

	h := newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil), withSelfTest(base, 0xF5, ptr(50), nil), withSelfTest(base, 0, nil, passed)}
	if code := h.run("selftest", "--json", "disk1"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	ev := events(t, h)
	if ev[0].Type != "step" || !strings.Contains(ev[0].Message, "short self-test") || ev[1].Type != "progress" || ev[1].Percent != 50 {
		t.Errorf("events %+v", ev)
	}
	if r := last(t, ev); r.Report == nil || len(r.Report.SelfTests) != 1 || *r.Report.SelfTests[0].Passed != true {
		t.Errorf("result %+v", r)
	}

	h = newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil), withSelfTest(base, 0, nil, failed)}
	if code := h.run("selftest", "--json", "disk1"); code != 3 {
		t.Errorf("failed test exit %d", code)
	}

	h = newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil), withSelfTest(base, 0xF9, ptr(90), nil)}
	if code := h.run("selftest", "--json", "-extended", "disk1"); code != 0 {
		t.Errorf("background exit %d", code)
	}
	if r := last(t, events(t, h)); r.Report == nil || r.Report.Values.SelfTestRemaining == nil {
		t.Errorf("background result %+v", r)
	}

	h = newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0xF3, ptr(30), passed)}
	if code := h.run("selftest", "-status", "--json", "disk1"); code != 0 || last(t, events(t, h)).Report == nil {
		t.Errorf("status exit %d", code)
	}

	h = newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil)}
	if code := h.runCancelled("selftest", "--json", "disk1"); code != 130 || last(t, events(t, h)).Type != "error" {
		t.Errorf("interrupted exit %d", code)
	}

	// USB: run, status, abort.
	h = newHarness(t).root()
	if code := h.run("selftest", "--json", "disk12"); code != 0 || len(h.sys.adapter.SelfTests) != 1 {
		t.Errorf("USB exit %d, tests %v", code, h.sys.adapter.SelfTests)
	}
	h = newHarness(t).root()
	if code := h.run("selftest", "--json", "-abort", "disk12"); code != 0 || h.sys.adapter.SelfTests[0] != 0x7F {
		t.Errorf("abort exit %d", code)
	}

	cases := []struct {
		name string
		mod  func(h *harness)
		args []string
		want string
		code int
	}{
		{"nvme", nil, []string{"disk0"}, "NVMe", 1},
		{"abort internal", nil, []string{"-abort", "disk1"}, "no way to abort", 1},
		{"usb without root", func(h *harness) { h.app.Euid = 501 }, []string{"disk12"}, "administrator rights", 1},
		{"usb unsupported", func(h *harness) { h.app.Euid = 0 }, []string{"disk4"}, "USB-to-NVMe", 1},
		{"usb session fails", func(h *harness) { h.app.Euid = 0; h.sys.usbErr = errors.New("libusb not found") }, []string{"disk12"}, "libusb", 1},
		{"start fails", func(h *harness) {
			h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil)}
			h.sys.startErr = errors.New("not permitted")
		}, []string{"disk1"}, "not permitted", 1},
		{"usb abort rejected", func(h *harness) {
			h.app.Euid = 0
			h.sys.adapter.Reject = func(cdb []byte) bool { return cdb[0] == 0x85 && cdb[4] == 0xD4 }
		}, []string{"-abort", "disk12"}, "rejected", 1},
		{"bad flag", nil, []string{"-x"}, "usage", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			if c.mod != nil {
				c.mod(h)
			}
			code := h.run(append([]string{"selftest", "--json"}, c.args...)...)
			e := last(t, events(t, h))
			if code != c.code || e.Type != "error" || !strings.Contains(e.Error, c.want) {
				t.Errorf("exit %d, %+v", code, e)
			}
		})
	}

	// No SMART at all: the result says so and the exit code is 1.
	h = newHarness(t)
	h.sys.data["disk1"] = nil
	h.sys.readErr["disk1"] = errors.New("IOKit says no")
	if code := h.run("selftest", "-status", "--json", "disk1"); code != 1 {
		t.Errorf("no SMART exit %d", code)
	}
}

func TestJSONNoUpdateHint(t *testing.T) {
	h := newHarness(t)
	release(t, h)
	h.app.StderrTTY = true
	h.run("list", "--json")
	if h.err() != "" {
		t.Errorf("hint in JSON mode: %q", h.err())
	}
}

var errPerm = &os.PathError{Op: "open", Path: "/dev/rdisk0", Err: syscall.EPERM}
