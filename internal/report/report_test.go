// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/smart"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

var update = flag.Bool("update", false, "rewrite the golden files")

func ptr[T any](v T) *T { return &v }

// golden compares got with testdata/<name>.golden (go test -update rewrites it).
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from golden file:\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func render(f func(p Printer)) string {
	var b bytes.Buffer
	f(Printer{W: &b})
	return b.String()
}

func elementsDisk() *disk.Disk {
	return &disk.Disk{ID: "disk12", Model: "Elements 25A3", Protocol: "USB", SMARTStatus: "Not Supported",
		Size: 12000105070592, BlockSize: 512,
		USB: &disk.USB{Vendor: "Western Digital", Product: "Elements 25A3", Serial: "5445535453455249414C3031",
			VendorID: 0x1058, ProductID: 0x25a3, Speed: 3}}
}

// elementsData decodes the anonymised real sectors of the WD Elements.
func elementsData(t *testing.T) *smart.Data {
	t.Helper()
	b, err := os.ReadFile("../ata/testdata/wd-elements-12tb.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ Raw map[string]string }
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	raw := map[string][]byte{}
	for k, v := range f.Raw {
		raw[k], _ = base64.StdEncoding.DecodeString(v)
	}
	logs := map[string][]byte{}
	for k, v := range raw {
		if strings.HasPrefix(k, "ata_devstat_") {
			logs[k] = v
		}
	}
	d, err := ata.Decode(ata.Sectors{Identify: raw[ata.RawIdentify], SmartData: raw[ata.RawSmartData],
		Thresholds: raw[ata.RawThresholds], SelfTestLog: raw[ata.RawSelfTestLog], ErrorLog: raw[ata.RawErrorLog], Logs: logs},
		drivedb.Load([]string{"../drivedb/testdata/drivedb.h"}))
	if err != nil {
		t.Fatal(err)
	}
	d.Source = "USB (ATA PASS-THROUGH)"
	return d
}

func appleSSD(t *testing.T) (*disk.Disk, *smart.Data) {
	t.Helper()
	b, err := os.ReadFile("../smart/testdata/smartctl-nvme.json")
	if err != nil {
		t.Fatal(err)
	}
	var d smart.Data
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	d.Source = "smartctl"
	yes := true
	return &disk.Disk{ID: "disk0", Model: "APPLE SSD AP0512Z", Protocol: "Apple Fabric", SMARTStatus: "Verified",
		Size: 500277792768, Internal: true, SolidState: &yes}, &d
}

func TestReportRealWDElements(t *testing.T) {
	var h health.Result
	out := render(func(p Printer) { h = p.Report(Input{Disk: elementsDisk(), Data: elementsData(t)}) })
	if h.Level != health.Good {
		t.Errorf("level %s", h.Level)
	}
	golden(t, "wd-elements", out)
}

func TestReportAppleSSD(t *testing.T) {
	d, s := appleSSD(t)
	golden(t, "apple-ssd", render(func(p Printer) { p.Report(Input{Disk: d, Data: s}) }))
}

func TestReportUSBWithoutSMART(t *testing.T) {
	golden(t, "usb-no-smart", render(func(p Printer) {
		p.Report(Input{Disk: elementsDisk(), Err: errors.New("no SMART-capable driver")})
	}))
	realtek := &disk.Disk{ID: "disk4", Model: "RTL9210B-CG", Protocol: "USB", Size: 1000204886016, SolidState: ptr(true),
		USB: &disk.USB{Vendor: "Realtek", Product: "RTL9210B-CG", Serial: "012345678966", VendorID: 0x0bda, ProductID: 0x9210, Speed: 4}}
	golden(t, "usb-nvme-bridge", render(func(p Printer) {
		p.Report(Input{Disk: realtek, USBNote: "USB-to-NVMe adapter (Realtek RTL9210) – not supported yet"})
	}))
}

func TestReportInternalError(t *testing.T) {
	d, _ := appleSSD(t)
	out := render(func(p Printer) {
		p.Report(Input{Disk: d, Err: errors.New("device is opened exclusively by another program")})
	})
	if !strings.Contains(out, "SMART data not available: device is opened exclusively") || strings.Contains(out, "sudo smartdisk usb") {
		t.Errorf("internal disk error:\n%s", out)
	}
}

// A drive with reset SMART data, defects, a failed self-test and an enclosure mismatch.
func TestReportProblems(t *testing.T) {
	d := elementsDisk()
	d.USB.Serial = "WD-WX11D0000000"
	s := &smart.Data{
		ModelName: "ST4000DM004-2CV104", ModelFamily: "Seagate BarraCuda 3.5 (SMR)", SerialNumber: "ZL2ABCDE",
		FirmwareVersion: "0001", RotationRate: ptr(5425), Source: "USB (ATA PASS-THROUGH)",
		SmartStatus: &smart.Status{Passed: true}, Temperature: &smart.Temperature{Current: 56},
		PowerOnTime: &smart.PowerOnTime{Hours: 12}, PowerCycleCount: ptr(int64(3)),
		Farm:     &smart.Farm{PowerOnHours: 31234, PowerCycles: 75, Serial: "ZL2ABCDE", Recording: "SMR", Assembled: "2023, week 48"},
		DevStats: &smart.DevStats{PowerOnHours: ptr(int64(31230)), HighestTemp: ptr(int64(61))},
		AtaSmartAttributes: smart.AttrTable{Table: []smart.Attr{
			{ID: 5, Name: "Reallocated_Sector_Ct", Value: 100, Worst: 100, Thresh: 10, Raw: smart.RawValue{Value: 8, String: "8"}},
			{ID: 9, Name: "Power_On_Hours", Value: 100, Worst: 100, Raw: smart.RawValue{Value: 12, String: "12h"}},
			{ID: 10, Name: "Spin_Retry_Count", Value: 90, Worst: 80, Thresh: 97, WhenFailed: "now", Raw: smart.RawValue{Value: 2}},
			{ID: 197, Name: "Current_Pending_Sector", Value: 100, Worst: 100},
		}},
	}
	s.AtaSmartSelfTestLog.Standard.Table = []smart.SelfTest{{Type: smart.Text{String: "Short offline"},
		Status: smart.SelfTestStatus{String: "Completed: read failure", Passed: ptr(false)}, LifetimeHours: 12}}
	s.AtaSmartData = &smart.SelfTestState{SelfTest: smart.SelfTestExec{Status: smart.SelfTestExecStatus{Value: 0xF5, RemainingPercent: ptr(50)}}}
	var h health.Result
	out := render(func(p Printer) { h = p.Report(Input{Disk: d, Data: s}) })
	if h.Level != health.Bad {
		t.Errorf("level %s", h.Level)
	}
	golden(t, "problems", out)
}

func TestDiskList(t *testing.T) {
	apple, _ := appleSSD(t)
	failing := &disk.Disk{ID: "disk6", Model: "OLD HDD", Protocol: "SATA", SMARTStatus: "Failing", Size: 2e12, SolidState: ptr(false), Internal: true}
	odd := &disk.Disk{ID: "disk7", Model: "Card Reader", Protocol: "USB", SMARTStatus: "Unknown", Size: 64e9,
		USB: &disk.USB{Speed: 2}}
	disks := []*disk.Disk{apple, failing, elementsDisk(), odd}
	golden(t, "list", render(func(p Printer) { p.DiskList(disks, false) }))
	golden(t, "list-numbered", render(func(p Printer) { p.DiskList(disks, true) }))
}

func TestColouredOutput(t *testing.T) {
	var b bytes.Buffer
	p := Printer{W: &b, Style: term.Style{Color: true}}
	p.Report(Input{Disk: elementsDisk(), Data: elementsData(t)})
	out := b.String()
	if !strings.Contains(out, term.Bold+term.Green+"● GOOD"+term.Reset) || !strings.Contains(out, term.Green+"✓ consistent"+term.Reset) {
		t.Error("expected colored health and cross-check")
	}
	if term.StripANSI(out) != render(func(p Printer) { p.Report(Input{Disk: elementsDisk(), Data: elementsData(t)}) }) {
		t.Error("colored and plain output must differ only in escape codes")
	}
	for l, code := range map[health.Level]string{health.Good: term.Green, health.Caution: term.Yellow, health.Bad: term.Red, health.Unknown: term.Dim} {
		if LevelCode(l) != code {
			t.Errorf("LevelCode(%s)", l)
		}
	}
}

func TestRowSkipsEmptyAndHeaderWidth(t *testing.T) {
	out := render(func(p Printer) {
		p.Row("Empty", "")
		p.Header(strings.Repeat("x", 100))
	})
	if strings.Contains(out, "Empty") || !strings.HasSuffix(strings.TrimSpace(out), "━━━") {
		t.Errorf("%q", out)
	}
}

func loggedErrors(n int) *smart.Data {
	d := &smart.Data{}
	d.AtaSmartErrorLog.Summary.Count = 119
	for i := range n {
		d.AtaSmartErrorLog.Summary.Table = append(d.AtaSmartErrorLog.Summary.Table, smart.ErrorEntry{
			ErrorNumber: 119 - i, LifetimeHours: int64(4711 - i),
			CompletionRegisters: smart.ErrorRegisters{Error: 0x40, Status: 0x51, LBA: 123456},
			ErrorDescription:    "Error: UNC at LBA = 0x0001e240 = 123456",
			PreviousCommands:    []smart.ErrorCommand{{CommandName: "FLUSH CACHE EXT"}, {CommandName: "READ FPDMA QUEUED"}},
		})
	}
	return d
}

func TestErrorLogTable(t *testing.T) {
	got := render(func(p Printer) { p.ErrorLogTable(loggedErrors(5)) })
	for _, want := range []string{
		"ATA error log – 119 errors since manufacture, 5 still logged",
		"#119        4,711  UNC            123,456           READ FPDMA QUEUED",
		"#115",
		"Registers and the commands before each error: --json",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("table lacks %q:\n%s", want, got)
		}
	}
	got = render(func(p Printer) { p.ErrorLogTable(loggedErrors(12)) })
	if strings.Contains(got, "#109") || !strings.Contains(got, "… 2 more") {
		t.Errorf("long log not cut at %d:\n%s", ErrorLogShown, got)
	}
}

func TestEmptyErrorLog(t *testing.T) {
	d := &smart.Data{DevStats: &smart.DevStats{ReportedUncorrectable: new(int64(119))}}
	d.AtaSmartErrorLog.Summary.Revision = 1
	got := render(func(p Printer) { p.EmptyErrorLog(d) })
	for _, want := range []string{
		"ATA error log – empty, the drive has logged no failed command",
		"The 119 uncorrectable errors in the device statistics are only counted there",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	d = &smart.Data{}
	d.AtaSmartErrorLog.Summary = smart.ErrorTable{Revision: 1, Count: 4}
	got = render(func(p Printer) { p.EmptyErrorLog(d) })
	if want := "4 errors since manufacture, none still logged"; !strings.Contains(got, want) || strings.Contains(got, "device statistics") {
		t.Errorf("count without entries:\n%s", got)
	}
}

func TestErrorLogNotReturned(t *testing.T) {
	d := &smart.Data{DevStats: &smart.DevStats{ReportedUncorrectable: new(int64(119))},
		ErrorLogProblem: "SMART READ LOG 0x01: aborted; READ LOG EXT 0x03: not in the drive's log directory"}
	got := render(func(p Printer) { p.EmptyErrorLog(d) })
	for _, want := range []string{
		"ATA error log – not returned by the drive or the USB adapter",
		"SMART READ LOG 0x01: aborted",
		"READ LOG EXT 0x03: not in the drive's log directory",
		"Without the log there are no details about the 119 uncorrectable errors",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "only counted there") {
		t.Errorf("claims the drive keeps no details:\n%s", got)
	}
}

func TestErrorLogTableWithoutLBA(t *testing.T) {
	d := &smart.Data{}
	d.AtaSmartErrorLog.Summary = smart.ErrorTable{Count: 1, Table: []smart.ErrorEntry{{
		ErrorNumber: 1, LifetimeHours: 20988, CompletionRegisters: smart.ErrorRegisters{Error: 0x04, Status: 0x51},
		ErrorDescription: "Error: ABRT (drive active or idle)",
		PreviousCommands: []smart.ErrorCommand{{CommandName: "SMART READ LOG"}},
	}}}
	got := render(func(p Printer) { p.ErrorLogTable(d) })
	if want := "#1         20,988  ABRT           –                 SMART READ LOG"; !strings.Contains(got, want) {
		t.Errorf("table lacks %q:\n%s", want, got)
	}
}
