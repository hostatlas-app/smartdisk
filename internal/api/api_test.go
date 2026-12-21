// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/readtest"
	"github.com/hostatlas-app/smartdisk/internal/rescue"
	"github.com/hostatlas-app/smartdisk/internal/sat/sattest"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name string, v any) {
	t.Helper()
	var b bytes.Buffer
	if err := Write(&b, v); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", name+".golden.json")
	if *update {
		_ = os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if !bytes.Equal(b.Bytes(), want) {
		t.Errorf("%s differs from %s:\n%s", name, path, b.String())
	}
}

var elementsDisk = &disk.Disk{ID: "disk12", Model: "Elements 25A3", Protocol: "USB", SMARTStatus: "Not Supported",
	Size: 12000105070592, BlockSize: 512, SolidState: ptr(false),
	USB: &disk.USB{Vendor: "Western Digital", Product: "Elements 25A3", VendorID: 0x1058, ProductID: 0x25a3, Speed: 3}}

func elements(t *testing.T) *smart.Data {
	raw := sattest.ElementsSectors(t)
	logs := map[string][]byte{}
	for k, v := range raw {
		if strings.HasPrefix(k, "ata_devstat_") {
			logs[k] = v
		}
	}
	d, err := ata.Decode(ata.Sectors{Identify: raw[ata.RawIdentify], SmartData: raw[ata.RawSmartData], Thresholds: raw[ata.RawThresholds],
		SelfTestLog: raw[ata.RawSelfTestLog], ErrorLog: raw[ata.RawErrorLog], Logs: logs}, drivedb.New(""))
	if err != nil {
		t.Fatal(err)
	}
	d.Source = "USB (ATA PASS-THROUGH)"
	return d
}

func TestReportElements(t *testing.T) {
	r := NewReport(elementsDisk, elements(t), nil, "")
	if r.Schema != Schema || !r.HasSMART || r.Health.Level != "GOOD" || r.DriveID == "" {
		t.Errorf("report %+v", r)
	}
	if r.Values.PowerOnHours == nil || *r.Values.PowerOnHours != 4505 {
		t.Errorf("hours %v", r.Values.PowerOnHours)
	}
	if cc := r.Values.CrossCheck; cc == nil || !cc.Consistent || len(cc.Sources) != 2 || cc.Sources[1].Name != "device statistics" {
		t.Errorf("cross-check %+v", cc)
	}
	if r.Values.Reallocated == nil || r.Values.CRCErrors == nil || r.Values.HighestTemperatureC == nil {
		t.Errorf("values %+v", r.Values)
	}
	crit := 0
	for _, a := range r.Attributes {
		if a.Critical {
			crit++
		}
	}
	if len(r.Attributes) != 18 || crit != 3 {
		t.Errorf("%d attributes, %d critical", len(r.Attributes), crit)
	}
	if r.Disk.USB == nil || !r.Disk.USB.SMARTOverUSB || r.Disk.USB.VendorID != "1058" || r.Disk.Kind != "hdd" {
		t.Errorf("disk %+v %+v", r.Disk, r.Disk.USB)
	}
	golden(t, "report-elements", r)
}

func TestReportWithoutSMART(t *testing.T) {
	d := *elementsDisk
	d.SolidState = nil
	r := NewReport(&d, nil, errors.New("no SMART-capable driver for this disk"), "USB-to-NVMe adapter (Realtek RTL9210) – not supported")
	if r.HasSMART || r.Health.Level != "UNKNOWN" || r.Error == "" || r.Disk.Kind != "unknown" {
		t.Errorf("report %+v", r)
	}
	if r.Disk.USB.SMARTOverUSB || r.Disk.USB.Unsupported == "" {
		t.Errorf("usb %+v", r.Disk.USB)
	}
	// Empty lists stay lists for the app's decoder.
	b, _ := json.Marshal(r)
	for _, want := range []string{`"attributes":[]`, `"self_tests":[]`, `"reasons":[]`, `"notes":[]`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("JSON lacks %s: %s", want, b)
		}
	}
	golden(t, "report-unreadable", r)
}

func TestReportNVMe(t *testing.T) {
	ssd := &disk.Disk{ID: "disk0", Model: "APPLE SSD AP0512Z", Protocol: "Apple Fabric", SMARTStatus: "Verified",
		Size: 500277792768, BlockSize: 4096, Internal: true, SolidState: ptr(true)}
	s := &smart.Data{ModelName: "APPLE SSD AP0512Z", SerialNumber: "TESTSERIAL0001", NvmeTotalCapacity: 500277792768,
		SmartStatus: &smart.Status{Passed: true}, Temperature: &smart.Temperature{Current: 32},
		PowerOnTime: &smart.PowerOnTime{Hours: 3019}, NvmeLog: &smart.NvmeHealth{PercentageUsed: 2, AvailableSpare: 100, AvailableSpareThreshold: 99}}
	r := NewReport(ssd, s, nil, "")
	if r.CapacityBytes != 500277792768 || r.Health.LifePercent == nil || *r.Health.LifePercent != 98 ||
		r.Values.AvailableSpare == nil || r.Values.MediaErrors == nil || r.Disk.USB != nil {
		t.Errorf("report %+v values %+v", r, r.Values)
	}
	if r.Values.CrossCheck != nil {
		t.Error("cross-check without a second source")
	}
}

func TestRunningSelfTest(t *testing.T) {
	s := elements(t)
	s.AtaSmartData.SelfTest.Status.Value = 0xF4
	s.AtaSmartData.SelfTest.Status.RemainingPercent = ptr(40)
	if r := NewReport(elementsDisk, s, nil, ""); r.Values.SelfTestRemaining == nil || *r.Values.SelfTestRemaining != 40 {
		t.Errorf("remaining %v", r.Values.SelfTestRemaining)
	}
}

func TestNewReadTest(t *testing.T) {
	res := &readtest.Result{
		Config:    readtest.Config{Size: 1 << 30, BlockSize: 512, Samples: 3, ChunkMiB: 1, Slow: 500 * time.Millisecond},
		BytesRead: 3 << 20, Busy: time.Second, Elapsed: 2 * time.Second,
		Errors: []readtest.ReadError{{Offset: 4096, Length: 4 << 20, Err: errors.New("input/output error")}},
		Slow:   []int64{8192}, Longest: 900 * time.Millisecond,
		Sections: []readtest.Section{{Label: "Sequential, start", Bytes: 1 << 20, Rate: 2e8}},
		Rates:    []float64{2e8, 5e7, 2e8}, RateOffsets: []int64{0, 1 << 29, 1<<30 - 1<<20},
		Dips:  []readtest.Dip{{Offset: 1 << 29, Rate: 5e7, Expected: 2e8}},
		Level: health.Bad, Verdict: "read errors found",
	}
	rt := NewReadTest(res)
	if rt.Mode != "samples" || rt.AvgBytesPerSec != 3<<20 || len(rt.ReadErrors) != 1 || rt.ReadErrors[0].Error != "input/output error" || rt.ReadErrors[0].Bytes != 4<<20 ||
		len(rt.Rates) != 3 || rt.Rates[1].Offset != 1<<29 || len(rt.Dips) != 1 || !rt.DipsEvaluated || rt.Level != "BAD" || rt.LongestReadMs != 900 {
		t.Errorf("%+v", rt)
	}
	res.Config.Full, res.Dips = true, nil
	if rt := NewReadTest(res); rt.Mode != "full" || rt.DipsEvaluated || rt.Dips == nil {
		t.Errorf("full scan / SSD: %+v", rt)
	}
}

func TestStream(t *testing.T) {
	var b bytes.Buffer
	s := NewStream(&b)
	s.Emit(Event{Type: "step", Message: "Ejecting disk12 …"})
	s.Emit(Event{Type: "progress", Phase: "samples", Sample: 1, Samples: 10, BytesPerSecond: math.Inf(1), Percent: math.NaN()})
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines %q", lines)
	}
	var e Event
	if err := json.Unmarshal([]byte(lines[1]), &e); err != nil || e.Sample != 1 || e.BytesPerSecond != 0 {
		t.Errorf("event %+v, %v", e, err)
	}
	if lines[0] != `{"type":"step","message":"Ejecting disk12 …"}` {
		t.Errorf("step %s", lines[0])
	}
}

func TestDiskKinds(t *testing.T) {
	if d := NewDisk(&disk.Disk{ID: "disk1", SolidState: ptr(true)}, ""); d.Kind != "ssd" || d.USB != nil {
		t.Errorf("%+v", d)
	}
}

func TestNewDrive(t *testing.T) {
	if NewDrive(nil) != nil || NewDrive(&smart.Data{LogicalBlockSize: 512}) != nil {
		t.Error("a drive without hardware details must be omitted")
	}
	off := false
	d := NewDrive(&smart.Data{Features: []smart.Feature{{Name: "TRIM"}, {Name: "APM", Enabled: &off}}})
	if d == nil || len(d.Features) != 2 || d.Features[0].Enabled != nil || *d.Features[1].Enabled {
		t.Errorf("features: %+v", d)
	}
	if d := NewDrive(&smart.Data{Device: smart.DeviceInfo{Protocol: "NVMe"}}); d == nil || d.Interface != "NVMe" {
		t.Errorf("NVMe: %+v", d)
	}
	zero := 0
	if d := NewDrive(&smart.Data{RotationRate: &zero}); d == nil || *d.RotationRPM != 0 || d.Features == nil {
		t.Errorf("SSD: %+v", d)
	}
}

func TestNewRescue(t *testing.T) {
	res := &rescue.Result{Size: 1 << 30, Rescued: 1<<30 - 512*1500, Bad: 512 * 1500, Errors: 1600,
		Elapsed: 90 * time.Second}
	for i := int64(0); i < 1500; i++ {
		res.BadAreas = append(res.BadAreas, rescue.Area{Pos: i * 4096, Size: 512, Status: rescue.Bad})
	}
	r := NewRescue(res, "/Volumes/Backup/disk4.img", "/Volumes/Backup/disk4.img.map", true, health.Bad, "unreadable")
	if len(r.BadAreas) != MaxBadAreas || r.BadAreasTotal != 1500 || r.BadAreas[1] != (Area{4096, 512}) {
		t.Errorf("bad areas: %d listed of %d", len(r.BadAreas), r.BadAreasTotal)
	}
	if !r.Complete || r.Interrupted || !r.Resumed || r.Level != "BAD" || r.DurationSeconds != 90 || r.ReadErrors != 1600 {
		t.Errorf("rescue %+v", r)
	}
	b, _ := json.Marshal(Event{Type: "result", Rescue: NewRescue(&rescue.Result{Size: 10, Pending: 10}, "a", "a.map", false, health.Unknown, "x")})
	if !strings.Contains(string(b), `"bad_areas":[]`) || !strings.Contains(string(b), `"complete":false`) {
		t.Errorf("json %s", b)
	}
}

func TestNewErrorLog(t *testing.T) {
	if NewErrorLog(&smart.Data{}) != nil {
		t.Error("error log for a drive without errors")
	}
	d := &smart.Data{}
	d.AtaSmartErrorLog.Summary = smart.ErrorTable{Count: 119, Table: []smart.ErrorEntry{{
		ErrorNumber: 119, LifetimeHours: 4711, ErrorDescription: "Error: UNC at LBA = 0x0000002a = 42",
		CompletionRegisters: smart.ErrorRegisters{Error: 0x40, Status: 0x51, LBA: 42, Count: 8},
		PreviousCommands: []smart.ErrorCommand{{CommandName: "READ DMA EXT", PowerupMilliseconds: 1234,
			Registers: smart.CommandRegisters{Command: 0x25, Count: 8, LBA: 42}}},
	}}}
	l := NewErrorLog(d)
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"count":119,"log":"summary","entries":[{"number":119,"lifetime_hours":4711,` +
		`"description":"Error: UNC at LBA = 0x0000002a = 42","error_register":64,"status_register":81,"lba":42,"count":8,` +
		`"commands":[{"name":"READ DMA EXT","command":37,"features":0,"count":8,"lba":42,"powerup_milliseconds":1234}]}]}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	// Only a count (entries unreadable): still reported, with no entries.
	d = &smart.Data{}
	d.AtaSmartErrorLog.Summary.Count = 3
	if l := NewErrorLog(d); l == nil || l.Count != 3 || len(l.Entries) != 0 {
		t.Errorf("count only: %+v", l)
	}
	// An empty log the drive returned is reported as empty, not left out.
	d = &smart.Data{}
	d.AtaSmartErrorLog.Summary.Revision = 1
	d.AtaSmartErrorLog.Extended.Revision = 1
	b, err = json.Marshal(NewErrorLog(d))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"count":0,"log":"extended","entries":[]}`; string(b) != want {
		t.Errorf("empty log: got %s, want %s", b, want)
	}
	// No log returned, with the reason.
	d = &smart.Data{ErrorLogProblem: "SMART READ LOG 0x01: aborted"}
	b, err = json.Marshal(NewErrorLog(d))
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"count":0,"log":"none","entries":[],"unavailable":"SMART READ LOG 0x01: aborted"}`; string(b) != want {
		t.Errorf("no log: got %s, want %s", b, want)
	}
}
