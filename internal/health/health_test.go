// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package health

import (
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/smart"
)

func ptr[T any](v T) *T { return &v }

// hdd is a healthy hard disk with SMART attributes.
func hdd() *smart.Data {
	return &smart.Data{
		ModelName: "WDC WD120EDBZ", SerialNumber: "5QG65M7F", RotationRate: ptr(7200),
		SmartStatus: &smart.Status{Passed: true},
		PowerOnTime: &smart.PowerOnTime{Hours: 4505}, PowerCycleCount: ptr(int64(919)),
		AtaSmartAttributes: smart.AttrTable{Table: []smart.Attr{
			{ID: 5, Name: "Reallocated_Sector_Ct", Value: 100},
			{ID: 9, Name: "Power_On_Hours", Value: 100, Raw: smart.RawValue{Value: 4505}},
		}},
	}
}

func nvme() *smart.Data {
	return &smart.Data{RotationRate: ptr(0), SmartStatus: &smart.Status{Passed: true},
		NvmeLog: &smart.NvmeHealth{PercentageUsed: 3, AvailableSpare: 100, AvailableSpareThreshold: 99}}
}

func has(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

func TestLevelString(t *testing.T) {
	for l, want := range map[Level]string{Unknown: "UNKNOWN", Good: "GOOD", Caution: "CAUTION", Bad: "BAD", Level(9): "UNKNOWN"} {
		if l.String() != want {
			t.Errorf("%d → %q", l, l.String())
		}
	}
}

func TestEvaluateBasics(t *testing.T) {
	if r := Evaluate(nil); r.Level != Unknown || r.LifePercent != -1 {
		t.Error("nil data is UNKNOWN")
	}
	if r := Evaluate(&smart.Data{}); r.Level != Unknown {
		t.Error("no SMART is UNKNOWN")
	}
	if r := Evaluate(hdd()); r.Level != Good || len(r.Reasons) != 0 || len(r.Hints) != 0 {
		t.Errorf("healthy HDD: %+v", r)
	}
	d := hdd()
	d.SmartStatus.Passed = false
	if r := Evaluate(d); r.Level != Bad || !has(r.Reasons, "overall status: FAILED") {
		t.Errorf("failed status: %+v", r)
	}
}

func TestEvaluateNVMe(t *testing.T) {
	r := Evaluate(nvme())
	if r.Level != Good || r.LifePercent != 97 {
		t.Errorf("healthy NVMe: %+v", r)
	}
	d := nvme()
	d.NvmeLog.CriticalWarning = 0x09
	if r := Evaluate(d); r.Level != Bad || len(r.Reasons) != 2 || !has(r.Reasons, "read-only") || !has(r.Reasons, "spare below") {
		t.Errorf("critical warnings: %+v", r)
	}
	d = nvme()
	d.NvmeLog.MediaErrors, d.NvmeLog.PercentageUsed, d.NvmeLog.NumErrLogEntries = 2, 95, 7
	r = Evaluate(d)
	if r.Level != Caution || !has(r.Reasons, "2 media") || !has(r.Reasons, "95 % of rated endurance") ||
		!has(r.Hints, "7 entries in the NVMe error log") || r.LifePercent != 5 {
		t.Errorf("media errors/endurance: %+v", r)
	}
	d.NvmeLog.PercentageUsed = 130 // drives may report > 100
	if r := Evaluate(d); r.LifePercent != 0 {
		t.Errorf("life must clamp at 0, got %d", r.LifePercent)
	}
}

func TestEvaluateAttributes(t *testing.T) {
	cases := []struct {
		name   string
		attr   smart.Attr
		level  Level
		reason string
		hint   string
	}{
		{"failing now", smart.Attr{ID: 1, Name: "Raw_Read_Error_Rate", WhenFailed: "now"}, Bad, "at or below the vendor threshold", ""},
		{"smartctl FAILING_NOW", smart.Attr{ID: 1, WhenFailed: "FAILING_NOW"}, Bad, "vendor threshold", ""},
		{"failed in the past", smart.Attr{ID: 1, WhenFailed: "past"}, Caution, "in the past", ""},
		{"reallocated", smart.Attr{ID: 5, Raw: smart.RawValue{Value: 8}}, Caution, "8 reallocated (bad) sectors", ""},
		{"pending", smart.Attr{ID: 197, Raw: smart.RawValue{Value: 1200}}, Caution, "1,200 sectors pending", ""},
		{"uncorrectable", smart.Attr{ID: 198, Raw: smart.RawValue{Value: 1}}, Caution, "1 uncorrectable sectors", ""},
		{"spin retries", smart.Attr{ID: 10, Raw: smart.RawValue{Value: 3}}, Good, "", "3 spin-up retries"},
		{"reported uncorrect", smart.Attr{ID: 187, Raw: smart.RawValue{Value: 2}}, Good, "", "2 reported uncorrectable"},
		{"CRC errors", smart.Attr{ID: 199, Raw: smart.RawValue{Value: 3}}, Good, "", "3 interface CRC errors"},
	}
	for _, c := range cases {
		d := hdd()
		d.AtaSmartAttributes.Table = append(d.AtaSmartAttributes.Table, c.attr)
		r := Evaluate(d)
		if r.Level != c.level || (c.reason != "" && !has(r.Reasons, c.reason)) || (c.hint != "" && !has(r.Hints, c.hint)) {
			t.Errorf("%s: %+v", c.name, r)
		}
	}
}

func TestSSDLifeFromAttribute(t *testing.T) {
	d := hdd()
	d.RotationRate = ptr(0)
	d.AtaSmartAttributes.Table = append(d.AtaSmartAttributes.Table, smart.Attr{ID: 233, Name: "Media_Wearout_Indicator", Value: 88})
	if r := Evaluate(d); r.LifePercent != 88 {
		t.Errorf("wearout attribute: %d", r.LifePercent)
	}
	d.RotationRate = ptr(7200) // the same attribute name on an HDD is ignored
	if r := Evaluate(d); r.LifePercent != -1 {
		t.Error("life attribute on an HDD")
	}
	ds := hdd()
	ds.RotationRate = ptr(0)
	ds.DevStats = &smart.DevStats{EnduranceUsedPercent: ptr(int64(12))}
	if r := Evaluate(ds); r.LifePercent != 88 {
		t.Errorf("device statistics endurance: %d", r.LifePercent)
	}
}

func TestSelfTestErrorLogTemperature(t *testing.T) {
	d := hdd()
	d.AtaSmartSelfTestLog.Standard.Table = []smart.SelfTest{{Type: smart.Text{String: "Extended offline"},
		Status: smart.SelfTestStatus{String: "Completed: read failure", Passed: ptr(false)}, LifetimeHours: 4000}}
	if r := Evaluate(d); r.Level != Caution || !has(r.Reasons, "last self-test failed (Extended offline, at 4,000 h)") {
		t.Errorf("failed self-test: %+v", r)
	}
	d.AtaSmartSelfTestLog.Standard.Table[0].Status.Passed = nil // aborted
	if r := Evaluate(d); r.Level != Good {
		t.Error("an aborted self-test is not a failure")
	}

	d = hdd()
	d.AtaSmartErrorLog.Summary.Count = 3
	if r := Evaluate(d); !has(r.Hints, "3 errors in the drive's ATA error log") {
		t.Error("error log hint")
	}

	for _, c := range []struct {
		data *smart.Data
		temp int
		hint bool
	}{{hdd(), 54, false}, {hdd(), 55, true}, {nvme(), 55, false}, {nvme(), 70, true}} {
		c.data.Temperature = &smart.Temperature{Current: c.temp}
		if r := Evaluate(c.data); has(r.Hints, "°C") != c.hint {
			t.Errorf("temperature %d °C: hints %v", c.temp, r.Hints)
		}
	}
}

func TestHourCrossChecks(t *testing.T) {
	d := hdd()
	d.DevStats = &smart.DevStats{PowerOnHours: ptr(int64(4505))}
	r := Evaluate(d)
	if r.Level != Good || len(HourSources(d)) != 2 || RealHours(d) != 4505 {
		t.Errorf("consistent: %+v", r)
	}

	// The classic resold-Seagate case: SMART reset to 12 h.
	d.PowerOnTime.Hours = 12
	d.Farm = &smart.Farm{PowerOnHours: 31234, PowerCycles: 75, Serial: "5QG65M7F"}
	d.DevStats.PowerOnHours = ptr(int64(31230))
	d.PowerCycleCount = ptr(int64(3))
	r = Evaluate(d)
	if r.Level != Caution || len(r.Reasons) != 3 || !has(r.Reasons, "Seagate FARM log shows 31,234 h") ||
		!has(r.Reasons, "device statistics shows 31,230 h") || !has(r.Reasons, "shows 75") || RealHours(d) != 31234 {
		t.Errorf("reset SMART: %+v", r)
	}

	d.Farm.Serial = "OTHER123"
	if r := Evaluate(d); !has(r.Reasons, "serial number in the FARM log (OTHER123) differs") {
		t.Error("FARM serial mismatch")
	}
	d.Farm.Serial = " 5qg65m7f "
	if r := Evaluate(d); has(r.Reasons, "serial number") {
		t.Error("serials must compare case- and space-insensitively")
	}
	if src := HourSources(&smart.Data{}); len(src) != 0 || RealHours(&smart.Data{}) != -1 {
		t.Error("no hour sources")
	}
}

func TestHoursMismatchBoundary(t *testing.T) {
	for _, c := range []struct {
		smart, other int64
		want         bool
	}{{1000, 1100, false}, {1000, 1101, true}, {10, 58, false}, {10, 59, true}, {5000, 4000, false}} {
		if HoursMismatch(c.smart, c.other) != c.want {
			t.Errorf("HoursMismatch(%d, %d)", c.smart, c.other)
		}
	}
}

func TestNotesAndRecording(t *testing.T) {
	d := hdd()
	d.DevStats = &smart.DevStats{ReportedUncorrectable: ptr(int64(4)), OverTempMinutes: ptr(int64(30))}
	d.AtaSmartAttributes.Table = append(d.AtaSmartAttributes.Table, smart.Attr{ID: 193, Name: "Load_Cycle_Count", Raw: smart.RawValue{Value: 350000}})
	d.ModelFamily = "Seagate BarraCuda 3.5 (SMR)"
	d.DBWarning = "This firmware may hang\n  after 5184 hours."
	r := Evaluate(d)
	for _, want := range []string{"4 uncorrectable errors", "30 min above its specified maximum", "350,000 head load cycles",
		"SMR (shingled)", "known issue for this model/firmware (smartmontools drive database): This firmware may hang after 5184 hours."} {
		if !has(r.Hints, want) {
			t.Errorf("missing hint %q in %v", want, r.Hints)
		}
	}
	if r.Level != Good {
		t.Error("notes must not change the rating")
	}

	n := nvme()
	n.NvmeLog.WarningTempMinutes, n.NvmeLog.CriticalTempMinutes = 5, 1
	if r := Evaluate(n); !has(r.Hints, "1 min above its critical") || has(r.Hints, "warning temperature") {
		t.Errorf("critical temperature time takes precedence: %v", r.Hints)
	}
	n.NvmeLog.CriticalTempMinutes = 0
	if r := Evaluate(n); !has(r.Hints, "5 min above its warning") {
		t.Error("warning temperature time")
	}

	for family, want := range map[string]string{"WD Red (CMR)": "CMR", "Seagate (SMR)": "SMR", "Ultrastar": "", "SMRT drives": ""} {
		if got := Recording(&smart.Data{ModelFamily: family}); got != want {
			t.Errorf("Recording(%q) = %q", family, got)
		}
	}
	if Recording(&smart.Data{ModelFamily: "x (SMR)", Farm: &smart.Farm{Recording: "CMR"}}) != "CMR" {
		t.Error("FARM must take precedence over the drive database")
	}
}

func TestUsageProfile(t *testing.T) {
	for _, c := range []struct {
		hours, cycles int64
		want          string
	}{
		{4505, 919, "≈ 4.9 h per power-on – regular desktop or external-drive use"},
		{30000, 50, "mostly continuous operation (server / NAS)"},
		{100, 200, "mostly short sessions"},
		{0, 5, ""}, {5, 0, ""},
	} {
		if got := UsageProfile(c.hours, c.cycles); !strings.Contains(got, c.want) || (c.want == "" && got != "") {
			t.Errorf("UsageProfile(%d, %d) = %q", c.hours, c.cycles, got)
		}
	}
}

func TestRealCycles(t *testing.T) {
	if RealCycles(&smart.Data{}) != -1 {
		t.Error("no source")
	}
	d := &smart.Data{PowerCycleCount: ptr(int64(3)), DevStats: &smart.DevStats{PowerOnResets: ptr(int64(70))}}
	if RealCycles(d) != 70 {
		t.Error("device statistics")
	}
	d.Farm = &smart.Farm{PowerCycles: 75}
	if RealCycles(d) != 75 {
		t.Error("FARM")
	}
}
