// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"encoding/json"
	"strings"
	"testing"
)

// Trimmed-down `smartctl --json -x` output of a SATA HDD with defects.
const ataJSON = `{
  "smartctl": {"exit_status": 0},
  "model_name": "WDC WD120EDAZ-11F3RA0", "serial_number": "5QG65M7F",
  "rotation_rate": 5400,
  "smart_status": {"passed": true},
  "temperature": {"current": 41},
  "power_on_time": {"hours": 18234},
  "power_cycle_count": 312,
  "ata_smart_attributes": {"table": [
    {"id": 1,   "name": "Raw_Read_Error_Rate",     "value": 100, "worst": 100, "thresh": 16, "when_failed": "", "raw": {"value": 0, "string": "0"}},
    {"id": 5,   "name": "Reallocated_Sector_Ct",   "value": 100, "worst": 100, "thresh": 5,  "when_failed": "", "raw": {"value": 8, "string": "8"}},
    {"id": 9,   "name": "Power_On_Hours",          "value": 98,  "worst": 98,  "thresh": 0,  "when_failed": "", "raw": {"value": 18234, "string": "18234"}},
    {"id": 197, "name": "Current_Pending_Sector",  "value": 100, "worst": 100, "thresh": 0,  "when_failed": "", "raw": {"value": 0, "string": "0"}},
    {"id": 199, "name": "UDMA_CRC_Error_Count",    "value": 200, "worst": 200, "thresh": 0,  "when_failed": "", "raw": {"value": 3, "string": "3"}}
  ]},
  "ata_smart_self_test_log": {"standard": {"table": [
    {"type": {"string": "Short offline"}, "status": {"string": "Completed without error", "passed": true}, "lifetime_hours": 18200}
  ]}}
}`

func parse(t *testing.T, s string) *SmartData {
	t.Helper()
	var d SmartData
	if err := json.Unmarshal([]byte(s), &d); err != nil {
		t.Fatal(err)
	}
	return &d
}

func TestATACaution(t *testing.T) {
	h := evaluate(parse(t, ataJSON))
	if h.Level != LevelCaution {
		t.Fatalf("level = %v, want CAUTION; reasons %v", h.Level.label(), h.Reasons)
	}
	if len(h.Reasons) != 1 || !strings.Contains(h.Reasons[0], "reallocated") {
		t.Errorf("reasons = %v", h.Reasons)
	}
	if len(h.Hints) != 1 || !strings.Contains(h.Hints[0], "CRC") {
		t.Errorf("hints = %v", h.Hints)
	}
}

func TestATAFailingNowIsBad(t *testing.T) {
	s := strings.Replace(ataJSON, `"thresh": 5,  "when_failed": ""`, `"thresh": 5,  "when_failed": "now"`, 1)
	if h := evaluate(parse(t, s)); h.Level != LevelBad {
		t.Fatalf("level = %v, want BAD", h.Level.label())
	}
}

func TestATAGood(t *testing.T) {
	s := strings.Replace(ataJSON, `"raw": {"value": 8, "string": "8"}`, `"raw": {"value": 0, "string": "0"}`, 1)
	if h := evaluate(parse(t, s)); h.Level != LevelGood {
		t.Fatalf("level = %v, want GOOD; %v", h.Level.label(), h.Reasons)
	}
}

func TestNVMe(t *testing.T) {
	good := `{"smart_status":{"passed":true},"nvme_smart_health_information_log":{"critical_warning":0,"percentage_used":3,"available_spare":100,"available_spare_threshold":99,"media_errors":0}}`
	h := evaluate(parse(t, good))
	if h.Level != LevelGood || h.LifePercent != 97 {
		t.Fatalf("got %v / %d%%", h.Level.label(), h.LifePercent)
	}
	bad := strings.Replace(good, `"critical_warning":0`, `"critical_warning":9`, 1) // spare + read-only
	h = evaluate(parse(t, bad))
	if h.Level != LevelBad || len(h.Reasons) != 2 {
		t.Fatalf("got %v %v", h.Level.label(), h.Reasons)
	}
}

func TestNoSMARTIsUnknown(t *testing.T) {
	if h := evaluate(nil); h.Level != LevelUnknown {
		t.Fatal("nil data should be UNKNOWN")
	}
}

func TestHelpers(t *testing.T) {
	if got := thousands(12000102973440); got != "12,000,102,973,440" {
		t.Error(got)
	}
	if got := decodedSerial("35514736354D3746"); got != "5QG65M7F" {
		t.Error(got)
	}
	if got := decodedSerial("012345678966"); got != "" {
		t.Errorf("plain serial decoded to %q", got)
	}
	for in, want := range map[string]string{"disk4": "disk4", "/dev/rdisk4s2": "disk4s2"} {
		if got, err := normalizeDiskID(in); err != nil || got != want {
			t.Errorf("%s → %s, %v", in, got, err)
		}
	}
}

func TestParseChoice(t *testing.T) {
	disks := []*Disk{{ID: "disk0"}, {ID: "disk4"}, {ID: "disk12"}}
	ids := func(ds []*Disk) string {
		var s []string
		for _, d := range ds {
			s = append(s, d.ID)
		}
		return strings.Join(s, ",")
	}
	for in, want := range map[string]string{
		"2":          "disk4",
		"1 3":        "disk0,disk12",
		"3,1, 3":     "disk12,disk0",
		"disk12s1":   "disk12",
		"/dev/disk4": "disk4",
	} {
		got, err := parseChoice(in, disks)
		if err != nil || ids(got) != want {
			t.Errorf("%q → %q, %v; want %q", in, ids(got), err, want)
		}
	}
	for _, bad := range []string{"0", "4", "abc", "disk7"} {
		if _, err := parseChoice(bad, disks); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}
