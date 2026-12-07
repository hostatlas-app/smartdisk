// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package nvme

import (
	"encoding/binary"
	"math"
	"testing"
)

func buffers() (id, log []byte) {
	id, log = make([]byte, IdentifySize), make([]byte, HealthSize)
	copy(id[4:], "TESTSERIAL0001      ")
	copy(id[24:], "APPLE SSD AP0512Z\x00\x00")
	copy(id[64:], "591     ")
	binary.LittleEndian.PutUint64(id[280:], 500277792768)
	log[0] = 0
	binary.LittleEndian.PutUint16(log[1:], 273+38)
	log[3], log[4], log[5] = 100, 99, 3
	binary.LittleEndian.PutUint64(log[32:], 418729717)
	binary.LittleEndian.PutUint64(log[48:], 192712030)
	binary.LittleEndian.PutUint64(log[112:], 217)
	binary.LittleEndian.PutUint64(log[128:], 3011)
	binary.LittleEndian.PutUint64(log[144:], 29)
	binary.LittleEndian.PutUint32(log[192:], 5)
	binary.LittleEndian.PutUint32(log[196:], 1)
	binary.LittleEndian.PutUint16(log[200:], 273+41)
	binary.LittleEndian.PutUint16(log[204:], 273+45) // sensor 2 not implemented (0)
	binary.LittleEndian.PutUint32(log[216:], 3)
	binary.LittleEndian.PutUint32(log[228:], 60)
	return
}

func TestDecode(t *testing.T) {
	id, log := buffers()
	d, err := Decode(id, log)
	if err != nil {
		t.Fatal(err)
	}
	if d.ModelName != "APPLE SSD AP0512Z" || d.SerialNumber != "TESTSERIAL0001" || d.FirmwareVersion != "591" {
		t.Errorf("identity %q %q %q", d.ModelName, d.SerialNumber, d.FirmwareVersion)
	}
	if d.NvmeTotalCapacity != 500277792768 || d.Device.Protocol != "NVMe" || *d.RotationRate != 0 {
		t.Error("capacity/protocol/rotation")
	}
	n := d.NvmeLog
	if n.Temperature != 38 || n.AvailableSpare != 100 || n.PercentageUsed != 3 || n.PowerOnHours != 3011 ||
		n.UnsafeShutdowns != 29 || n.WarningTempMinutes != 5 || n.CriticalTempMinutes != 1 ||
		n.ThermalTransitions1 != 3 || n.ThermalSeconds2 != 60 {
		t.Errorf("health: %+v", n)
	}
	if len(n.TempSensors) != 2 || n.TempSensors[0] != 41 || n.TempSensors[1] != 45 {
		t.Errorf("sensors %v", n.TempSensors)
	}
	if !d.SmartStatus.Passed || d.Temperature.Current != 38 || d.PowerOnTime.Hours != 3011 || *d.PowerCycleCount != 217 {
		t.Error("derived fields")
	}
	if len(d.Raw[RawIdentify]) != IdentifySize || len(d.Raw[RawHealth]) != HealthSize {
		t.Error("raw buffers must be kept")
	}
	if d.BytesWritten() != 192712030*512000 {
		t.Error("bytes written")
	}
}

func TestDecodeEdgeCases(t *testing.T) {
	id, log := buffers()
	log[0] = 0x09                                  // spare below threshold + read-only
	binary.LittleEndian.PutUint16(log[1:], 0)      // temperature not reported
	binary.LittleEndian.PutUint64(log[56:], 1)     // data units written: high 64 bits set
	binary.LittleEndian.PutUint64(log[32:], 1<<63) // above MaxInt64
	d, _ := Decode(id, log)
	if d.SmartStatus.Passed || d.Temperature != nil {
		t.Error("critical warning must fail the status; 0 K means no temperature")
	}
	if d.NvmeLog.DataUnitsWritten != math.MaxInt64 || d.NvmeLog.DataUnitsRead != math.MaxInt64 {
		t.Error("128-bit counters must clamp instead of turning negative")
	}
	if _, err := Decode(id[:100], log); err == nil {
		t.Error("short identify accepted")
	}
	if _, err := Decode(id, log[:10]); err == nil {
		t.Error("short health log accepted")
	}
}

func FuzzDecode(f *testing.F) {
	id, log := buffers()
	f.Add(id, log)
	f.Fuzz(func(t *testing.T, id, log []byte) {
		if d, err := Decode(id, log); err == nil && d.NvmeLog.DataUnitsRead < 0 {
			t.Fatal("negative counter")
		}
	})
}
