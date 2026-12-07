// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/sat/sattest"
)

// withRealtek adds an SSD behind a Realtek USB-to-NVMe adapter as disk6.
func withRealtek(h *harness) *harness {
	h.sys.disks = append(h.sys.disks, realtekDisk)
	h.sys.readErr["disk6"] = h.sys.readErr["disk4"]
	h.sys.adapter = sattest.NewNVMe(sattest.NVMeBuffers())
	return h
}

func TestUSBReadsAnSSDBehindARealtekAdapter(t *testing.T) {
	h := withRealtek(newHarness(t).root())
	code := h.run("usb", "disk6")
	h.expect(t, code, 0, []string{"TEST NVME SSD 1TB", "GOOD", "USB (NVMe PASS-THROUGH)", "1,234"}, nil)
	if h.sys.sessions != 1 {
		t.Errorf("%d sessions", h.sys.sessions)
	}
}

func TestJSONUSBOverNVMe(t *testing.T) {
	h := withRealtek(newHarness(t).root())
	if code := h.run("usb", "--json", "disk6"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	ev := events(t, h)
	r := last(t, ev)
	if r.Type != "result" || r.Report == nil || r.Report.Source != cli.SourceUSBNVMe || r.Report.Model != "TEST NVME SSD 1TB" ||
		r.Report.Values.PowerOnHours == nil || *r.Report.Values.PowerOnHours != 1234 {
		t.Errorf("result %+v", r.Report)
	}
	if !strings.Contains(ev[1].Message, "Reading identify data") {
		t.Errorf("steps %+v", ev)
	}
	// The adapter does not pass the commands through: the error says so.
	h = withRealtek(newHarness(t).root())
	h.sys.adapter = sattest.New(t)
	if code := h.run("usb", "--json", "disk6"); code != 1 || !strings.Contains(last(t, events(t, h)).Error, "Realtek's NVMe pass-through") {
		t.Errorf("exit %d: %s", code, h.out())
	}
}

func TestRealtekAdaptersAreListedAsReadable(t *testing.T) {
	h := withRealtek(newHarness(t))
	h.expect(t, h.run("info", "disk6"), 0, []string{"Read SMART over USB: sudo smartdisk usb disk6"}, nil)
	h = withRealtek(newHarness(t))
	h.expect(t, h.run("list", "--json"), 0, nil, nil)
	var l api.DiskList
	if err := json.Unmarshal(h.stdout.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	if d := l.Disks[len(l.Disks)-1]; d.ID != "disk6" || !d.USB.SMARTOverUSB || d.USB.Unsupported != "" {
		t.Errorf("disk6 %+v", d.USB)
	}
}

func TestNoSelfTestsThroughNVMeAdapters(t *testing.T) {
	h := withRealtek(newHarness(t).root())
	h.expect(t, h.run("selftest", "disk6"), 1, nil, []string{"self-tests cannot be started through a USB-to-NVMe adapter."})
	h = withRealtek(newHarness(t).root())
	if code := h.run("selftest", "--json", "disk6"); code != 1 || !strings.Contains(last(t, events(t, h)).Error, "USB-to-NVMe adapter") {
		t.Errorf("exit %d: %s", code, h.out())
	}
	if h.sys.sessions != 0 {
		t.Error("the disk was ejected for nothing")
	}
}
