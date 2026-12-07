// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package smart

import (
	"encoding/json"
	"os"
	"testing"
)

func ptr[T any](v T) *T { return &v }

// The JSON layout must stay compatible with real smartctl output.
func TestUnmarshalSmartctlNVMe(t *testing.T) {
	b, err := os.ReadFile("testdata/smartctl-nvme.json")
	if err != nil {
		t.Fatal(err)
	}
	var d Data
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	if d.ModelName != "APPLE SSD AP0512Z" || d.SerialNumber != "TESTSERIAL0001" || d.Device.Protocol != "NVMe" {
		t.Errorf("identity: %q %q %q", d.ModelName, d.SerialNumber, d.Device.Protocol)
	}
	if !d.HasSMART() || d.SmartStatus == nil || !d.SmartStatus.Passed {
		t.Error("SMART status missing")
	}
	n := d.NvmeLog
	if n == nil || n.PowerOnHours != 3011 || n.PercentageUsed != 3 || n.AvailableSpare != 100 {
		t.Fatalf("nvme log: %+v", n)
	}
	if d.PowerOnTime == nil || d.PowerOnTime.Hours != 3011 || d.Temperature == nil || d.PowerCycleCount == nil {
		t.Error("top-level power-on/temperature/cycles missing")
	}
	if d.BytesWritten() != n.DataUnitsWritten*512000 {
		t.Error("NVMe bytes written")
	}
}

func TestHasSMARTAndNil(t *testing.T) {
	var nilData *Data
	if nilData.HasSMART() || nilData.Attr(5) != nil || nilData.SelfTests() != nil ||
		nilData.ErrorLogCount() != 0 || nilData.BlockSize() != 512 || nilData.BytesRead() != -1 {
		t.Error("nil receiver must be safe")
	}
	if _, ok := nilData.SelfTestRunning(); ok {
		t.Error("nil receiver: no running test")
	}
	if (&Data{}).HasSMART() {
		t.Error("empty data has no SMART")
	}
	if !(&Data{SmartStatus: &Status{}}).HasSMART() || !(&Data{NvmeLog: &NvmeHealth{}}).HasSMART() ||
		!(&Data{AtaSmartAttributes: AttrTable{Table: []Attr{{ID: 1}}}}).HasSMART() {
		t.Error("any of status, NVMe log or attributes means SMART is present")
	}
}

func TestAttrSelfTestsErrorLog(t *testing.T) {
	d := &Data{AtaSmartAttributes: AttrTable{Table: []Attr{{ID: 5, Name: "Reallocated_Sector_Ct"}, {ID: 9}}}}
	if a := d.Attr(5); a == nil || a.Name != "Reallocated_Sector_Ct" {
		t.Error("Attr(5)")
	}
	if d.Attr(197) != nil {
		t.Error("missing attribute must be nil")
	}
	d.Attr(9).Raw.Value = 42 // returns a pointer into the table
	if d.AtaSmartAttributes.Table[1].Raw.Value != 42 {
		t.Error("Attr must return a pointer into the table")
	}

	d.AtaSmartSelfTestLog.Standard.Table = []SelfTest{{LifetimeHours: 1}}
	if len(d.SelfTests()) != 1 || d.SelfTests()[0].LifetimeHours != 1 {
		t.Error("standard self-test log")
	}
	d.AtaSmartSelfTestLog.Extended.Table = []SelfTest{{LifetimeHours: 2}}
	if d.SelfTests()[0].LifetimeHours != 2 {
		t.Error("extended log must take precedence")
	}

	d.AtaSmartErrorLog.Summary.Count = 3
	if d.ErrorLogCount() != 3 {
		t.Error("summary error count")
	}
	d.AtaSmartErrorLog.Extended.Count = 7
	if d.ErrorLogCount() != 7 {
		t.Error("extended error count must take precedence")
	}
}

func TestHostIO(t *testing.T) {
	ata := &Data{AtaSmartAttributes: AttrTable{Table: []Attr{
		{ID: 241, Name: "Total_LBAs_Written", Raw: RawValue{Value: 1000}},
		{ID: 242, Name: "Total_LBAs_Read", Raw: RawValue{Value: 10}},
	}}}
	if ata.BytesWritten() != 512000 || ata.BytesRead() != 5120 {
		t.Errorf("ATA LBAs: %d %d", ata.BytesWritten(), ata.BytesRead())
	}

	// A vendor attribute 241 with another meaning must not be read as LBAs.
	vendor := &Data{AtaSmartAttributes: AttrTable{Table: []Attr{{ID: 241, Name: "Host_Writes_32MiB", Raw: RawValue{Value: 5}}}}}
	if vendor.BytesWritten() != -1 {
		t.Error("vendor attribute 241 misread")
	}

	// Device Statistics with a 4Kn logical block size.
	ds := &Data{LogicalBlockSize: 4096, DevStats: &DevStats{LogicalSectorsWritten: ptr(int64(3)), LogicalSectorsRead: ptr(int64(2))}}
	if ds.BytesWritten() != 3*4096 || ds.BytesRead() != 2*4096 {
		t.Errorf("devstat: %d %d", ds.BytesWritten(), ds.BytesRead())
	}
	if (&Data{DevStats: &DevStats{}}).BytesRead() != -1 {
		t.Error("devstat without the counter is unknown")
	}
}

func TestSelfTestRunning(t *testing.T) {
	d := &Data{AtaSmartData: &SelfTestState{}}
	if _, ok := d.SelfTestRunning(); ok {
		t.Error("status 0 is not running")
	}
	d.AtaSmartData.SelfTest.Status.Value = 0xF7
	d.AtaSmartData.SelfTest.Status.RemainingPercent = ptr(70)
	if rem, ok := d.SelfTestRunning(); !ok || rem != 70 {
		t.Errorf("running: %d %v", rem, ok)
	}
	d.AtaSmartData.SelfTest.Status.RemainingPercent = nil
	if rem, ok := d.SelfTestRunning(); !ok || rem != 0 {
		t.Error("running without percentage")
	}
}
