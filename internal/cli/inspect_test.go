// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// inspectable gives disk ID a small readable surface.
func inspectable(h *harness, id string) *harness {
	cli.SelfTestPoll = 1
	buf := make([]byte, 16*MiB)
	h.sys.raw = &rawDisk{Reader: bytes.NewReader(buf), buf: buf, fail: map[int64]error{}, slow: map[int64]time.Duration{}, advance: h.advance}
	for i, d := range h.sys.disks {
		if d.ID == id {
			c := *d
			c.Size = int64(len(buf))
			h.sys.disks[i] = &c
		}
	}
	return h
}

var (
	passedLog = []smart.SelfTest{{Type: smart.Text{String: "Short offline"},
		Status: smart.SelfTestStatus{String: "Completed without error", Passed: ptr(true)}, LifetimeHours: 4506}}
	failedLog = []smart.SelfTest{{Type: smart.Text{String: "Short offline"},
		Status: smart.SelfTestStatus{String: "Completed: read failure", Passed: ptr(false)}, LifetimeHours: 4506}}
)

// sataSelfTest queues the SMART answers of disk1 for a short self-test that ends with log.
func sataSelfTest(t *testing.T, h *harness, log []smart.SelfTest) {
	base := elementsData(t)
	idle := withSelfTest(base, 0, nil, nil)
	h.sys.reads["disk1"] = []*smart.Data{idle, idle, withSelfTest(base, 0xF5, ptr(50), nil), withSelfTest(base, 0, nil, log)}
}

func TestInspectSATA(t *testing.T) {
	h := inspectable(newHarness(t).root(), "disk1")
	sataSelfTest(t, h, passedLog)
	h.cloud.knowsTestDrive = true
	h.expect(t, h.run("inspect", "disk1"), 4, []string{
		"Used-drive check disk1 · WDC WD120EDBZ-11B1HA0 · 16.8 MB",
		"Health                  ● SMART rates the drive GOOD",
		"Tampering               ● no sign of reset SMART values",
		"Self-test               ● the drive's short self-test passed",
		"Surface                 ● 2.0 GB read without errors",
		"Wear                    ● 4,505 h powered on",
		"History                 ● 4 earlier report(s) in the SmartDisk Cloud, 1 with values that went backwards",
		"Drive history           https://smartdisk.cloud/d/HD-CVSBR-38SFH",
		"Advice                  ● Caution",
		"Documented by SmartDisk",
	}, []string{"Reading the surface of disk1 (read-only)", "Running the drive's short self-test (about 2 min)",
		"Looking up the drive's history"})
	if strings.Join(h.sys.started, ",") != "disk1:1" {
		t.Errorf("started %v", h.sys.started)
	}
	if len(h.cloud.uploads) != 0 {
		t.Error("uploaded without asking")
	}
}

func TestInspectFailures(t *testing.T) {
	// The drive's own test fails: avoid it.
	h := inspectable(newHarness(t).root(), "disk1")
	sataSelfTest(t, h, failedLog)
	h.expect(t, h.run("inspect", "disk1", "-no-cloud"), 3, []string{
		"Self-test               ● the drive's short self-test failed: Completed: read failure",
		"History                 ● not looked up (-no-cloud)", "Advice                  ● Avoid"}, nil)

	// Surface errors: avoid it.
	h = inspectable(newHarness(t).root(), "disk1")
	for off := int64(0); off < 16*MiB; off += MiB {
		h.sys.raw.fail[off] = errors.New("input/output error")
	}
	h.expect(t, h.run("inspect", "disk1", "-no-selftest", "-no-cloud"), 3, []string{
		"Self-test               ● not run (-no-selftest)", "Advice                  ● Avoid"}, nil)

	// No raw access.
	h = inspectable(newHarness(t).root(), "disk1")
	h.sys.rawErr = os.ErrPermission
	h.expect(t, h.run("inspect", "disk1", "-no-selftest", "-no-cloud"), 0, []string{
		"Surface                 ● the disk could not be opened: permission denied – macOS needs Full Disk Access", "Advice                  ● Recommended"}, nil)
	h = inspectable(newHarness(t).root(), "disk1")
	h.sys.rawErr = errors.New("busy")
	h.expect(t, h.run("inspect", "disk1", "-no-selftest", "-no-cloud"), 0, []string{"the disk could not be opened: busy"}, nil)

	// The cloud cannot be reached.
	h = inspectable(newHarness(t).root(), "disk1")
	h.app.Cloud = cloud.New("http://127.0.0.1:1", "smartdisk-test")
	h.expect(t, h.run("inspect", "disk1", "-no-selftest"), 0, []string{"History                 ● the SmartDisk Cloud could not be asked"}, nil)
}

func TestInspectMore(t *testing.T) {
	// SMART contradicts the drive's own statistics: avoid it.
	h := inspectable(newHarness(t).root(), "disk1")
	reset := *elementsData(t)
	reset.DevStats = &smart.DevStats{PowerOnHours: ptr(int64(40000))}
	h.sys.data["disk1"] = &reset
	h.expect(t, h.run("inspect", "disk1", "-no-selftest", "-no-cloud"), 3, []string{
		"Tampering               ● SMART shows 4,505 power-on hours, but the device statistics shows 40,000 h"}, nil)

	// The read test cannot run.
	h = inspectable(newHarness(t).root(), "disk1")
	h.sys.disks[1].BlockSize = 3
	h.expect(t, h.run("inspect", "disk1", "-no-selftest", "-no-cloud"), 0, []string{"the read test failed: invalid block size 3"}, nil)

	// An internal disk without SMART.
	h = inspectable(newHarness(t).root(), "disk1")
	h.sys.data["disk1"] = nil
	h.expect(t, h.run("inspect", "disk1", "-no-cloud"), 1, []string{"Self-test               ● SMART could not be read"}, nil)
	if len(h.sys.started) != 0 {
		t.Errorf("started %v", h.sys.started)
	}

	// Stopped while the self-test runs: the drive finishes it on its own.
	h = inspectable(newHarness(t).root(), "disk1")
	sataSelfTest(t, h, passedLog)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.sys.onRead = func(string) {
		if len(h.sys.reads["disk1"]) == 2 { // the test has started
			cancel()
		}
	}
	h.expect(t, h.app.Main(ctx, []string{"inspect", "disk1"}), 130, []string{"Self-test               ● the check was stopped"}, nil)
}

func TestInspectSelfTestProblems(t *testing.T) {
	base := elementsData(t)
	cases := []struct {
		name  string
		setup func(h *harness)
		want  string
	}{
		{"running", func(h *harness) {
			h.sys.reads["disk1"] = []*smart.Data{base, withSelfTest(base, 0xF3, ptr(30), nil)}
		}, "another self-test is already running"},
		{"start fails", func(h *harness) {
			h.sys.reads["disk1"] = []*smart.Data{base, withSelfTest(base, 0, nil, nil)}
			h.sys.startErr = errors.New("not permitted")
		}, "the self-test could not be started: not permitted"},
		{"progress fails", func(h *harness) {
			h.sys.reads["disk1"] = []*smart.Data{base, withSelfTest(base, 0, nil, nil), {}}
		}, "reading the self-test's progress failed"},
		{"timeout", func(h *harness) {
			h.step = time.Minute
			h.sys.reads["disk1"] = []*smart.Data{base, withSelfTest(base, 0, nil, nil)}
			h.sys.data["disk1"] = withSelfTest(base, 0xF9, ptr(90), nil)
		}, "the self-test takes longer than expected"},
		{"no result", func(h *harness) {
			idle := withSelfTest(base, 0, nil, nil)
			h.sys.reads["disk1"] = []*smart.Data{idle, idle, idle}
		}, "the self-test gave no verdict"},
		{"prepare fails", func(h *harness) {
			h.sys.reads["disk1"] = []*smart.Data{base, {}}
		}, "the self-test could not be prepared"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := inspectable(newHarness(t).root(), "disk1")
			c.setup(h)
			h.run("inspect", "disk1", "-no-cloud")
			if !strings.Contains(h.out(), c.want) {
				t.Errorf("lacks %q:\n%s", c.want, h.out())
			}
		})
	}
}

func TestInspectNVMe(t *testing.T) {
	h := newHarness(t).root()
	rawSSD(h, 16*MiB)
	h.expect(t, h.run("inspect", "disk0"), 0, []string{
		"Self-test               ● macOS does not let programs start self-tests on NVMe SSDs",
		"History                 ● no earlier reports in the SmartDisk Cloud", "Advice                  ● Recommended"}, nil)
	if len(h.sys.started) != 0 {
		t.Errorf("started %v", h.sys.started)
	}
}

func TestInspectUSB(t *testing.T) {
	// SAT: SMART and the self-test in one session, after the surface.
	h := inspectable(newHarness(t).root(), "disk12")
	h.expect(t, h.run("inspect", "disk12", "-no-cloud"), 0, []string{"Self-test               ● the drive's short self-test passed"},
		[]string{"Ejecting disk12"})
	if h.sys.sessions != 1 || len(h.sys.adapter.SelfTests) != 1 {
		t.Errorf("%d sessions, self-tests %v", h.sys.sessions, h.sys.adapter.SelfTests)
	}

	// Asked first when interactive: no means nothing happens.
	h = inspectable(newHarness(t).root().interactive("n\n"), "disk12")
	h.expect(t, h.run("inspect", "disk12", "-no-cloud"), 0, []string{"is ejected for a moment", "Eject it and continue? [Y/n]"}, nil)
	if h.sys.sessions != 0 || strings.Contains(h.out(), "Advice") {
		t.Errorf("ran after no: %d sessions", h.sys.sessions)
	}
	h = inspectable(newHarness(t).root().interactive("\n"), "disk12")
	h.expect(t, h.run("inspect", "disk12", "-no-cloud"), 0, []string{"Eject it and continue?", "Self-test               ● the drive's short self-test passed"}, nil)

	// USB-to-NVMe: SMART, but no self-test.
	h = inspectable(withRealtek(newHarness(t).root()), "disk6")
	h.expect(t, h.run("inspect", "disk6", "-no-cloud"), 0, []string{
		"Self-test               ● self-tests cannot be started through a USB-to-NVMe adapter", "Wear                    ● 1,234 h"}, nil)

	// An adapter without pass-through: no SMART, the advice is unknown.
	h = inspectable(newHarness(t).root(), "disk4")
	h.expect(t, h.run("inspect", "disk4"), 1, []string{
		"Health                  ● SMART could not be read", "History                 ● no serial number to look up",
		"Advice                  ● Unknown"}, nil)
	if h.sys.sessions != 0 {
		t.Error("ejected for nothing")
	}

	// The session fails.
	h = inspectable(newHarness(t).root(), "disk12")
	h.sys.usbErr = errors.New("libusb not found")
	h.expect(t, h.run("inspect", "disk12"), 1, []string{"Self-test               ● SMART could not be read"}, nil)
}

func TestInspectUpload(t *testing.T) {
	h := inspectable(newHarness(t).root().interactive("y\n"), "disk1")
	h.expect(t, h.run("inspect", "disk1", "-no-selftest", "-no-cloud"), 0, []string{"● stored"}, nil)
	if len(h.cloud.uploads) != 1 || !bytes.Contains(h.cloud.uploads[0], []byte(`"read_test"`)) {
		t.Errorf("uploads %d", len(h.cloud.uploads))
	}
}

func TestInspectStoppedAndUsage(t *testing.T) {
	h := inspectable(newHarness(t).root().interactive("y\n"), "disk1")
	h.expect(t, h.runCancelled("inspect", "disk1"), 130, []string{"Stopped – the advice only covers what was checked so far.",
		"Self-test               ● the check was stopped", "History                 ● the check was stopped"}, nil)
	if strings.Contains(h.out(), "Upload") {
		t.Error("upload offered after stopping")
	}

	h = newHarness(t)
	h.expect(t, h.run("inspect", "disk1"), 1, nil, []string{"sudo smartdisk inspect disk1"})
	h = newHarness(t).root()
	h.expect(t, h.run("inspect"), 2, nil, []string{"Usage: sudo smartdisk inspect"})
	h = newHarness(t).root()
	h.expect(t, h.run("inspect", "-x"), 2, nil, nil)
	h = newHarness(t).root()
	h.expect(t, h.run("inspect", "disk9"), 1, nil, []string{"not found"})
	h = newHarness(t).root().interactive("q\n")
	h.expect(t, h.run("inspect"), 0, nil, nil)
}

func TestJSONInspect(t *testing.T) {
	h := inspectable(newHarness(t).root(), "disk1")
	h.app.StderrTTY = true
	sataSelfTest(t, h, passedLog)
	if code := h.run("inspect", "--json", "disk1", "-no-cloud"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	ev := events(t, h)
	phases := map[string]bool{}
	for _, e := range ev {
		phases[e.Phase] = true
	}
	if !phases["sequential"] || !phases["samples"] || !phases["selftest"] || !phases["surface"] || !phases["smart"] {
		t.Errorf("phases %v", phases)
	}
	r := last(t, ev).Inspection
	if r == nil || r.Advice != "recommended" || len(r.Checks) != 6 || r.ReadTest == nil || r.Report == nil ||
		!strings.Contains(r.Report.Capture, `"read_test"`) || r.CloudReports != 0 {
		t.Fatalf("inspection %+v", r)
	}

	h = inspectable(newHarness(t).root(), "disk1")
	h.cloud.knowsTestDrive = true
	h.run("inspect", "--json", "disk1", "-no-selftest")
	if r := last(t, events(t, h)).Inspection; r.CloudReports != 2 || r.CloudDriveURL == "" || r.Advice != "caution" {
		t.Errorf("inspection %+v", r)
	}

	h = inspectable(newHarness(t).root(), "disk1")
	if code := h.runCancelled("inspect", "--json", "disk1"); code != 130 || !last(t, events(t, h)).Inspection.Interrupted ||
		last(t, events(t, h)).Inspection.Report.Capture != "" {
		t.Errorf("exit %d: %s", code, h.out())
	}

	h = newHarness(t)
	if code := h.run("inspect", "--json", "disk1"); code != 1 || !strings.Contains(last(t, events(t, h)).Error, "administrator rights") {
		t.Errorf("exit %d: %s", code, h.out())
	}
	h = newHarness(t)
	if code := h.run("inspect", "--json", "-x"); code != 2 {
		t.Errorf("exit %d", code)
	}
	h = newHarness(t)
	if code := h.run("inspect", "--json"); code != 2 {
		t.Errorf("exit %d", code)
	}
}
