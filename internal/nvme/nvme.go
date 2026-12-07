// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package nvme decodes the NVMe Identify Controller structure and the
// SMART / Health Information log page into smartdisk's health data model.
// It performs no I/O.
package nvme

import (
	"encoding/binary"
	"errors"
	"math"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// Sizes of the two structures (NVM Express base specification).
const (
	IdentifySize = 4096
	HealthSize   = 512
)

// Raw-sector names used in smart.Data.Raw and in cloud uploads.
const (
	RawIdentify = "nvme_identify"
	RawHealth   = "nvme_smart_log"
)

// u128 reads a little-endian 128-bit counter, clamped to MaxInt64.
func u128(b []byte, off int) int64 {
	lo := binary.LittleEndian.Uint64(b[off:])
	hi := binary.LittleEndian.Uint64(b[off+8:])
	if hi != 0 || lo > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(lo)
}

func u32(b []byte, off int) int64 { return int64(binary.LittleEndian.Uint32(b[off:])) }

func text(b []byte) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r > 126 {
			return -1
		}
		return r
	}, string(b)))
}

// Decode turns the Identify Controller data and the health log into the
// health data model. Both buffers are kept unmodified in Data.Raw.
func Decode(identify, health []byte) (*smart.Data, error) {
	if len(identify) < IdentifySize || len(health) < HealthSize {
		return nil, errors.New("nvme: identify or health log too short")
	}
	zero := 0
	d := &smart.Data{
		SerialNumber:      text(identify[4:24]),
		ModelName:         text(identify[24:64]),
		FirmwareVersion:   text(identify[64:72]),
		NvmeTotalCapacity: u128(identify, 280), // TNVMCAP; 0 if not reported
		Device:            smart.DeviceInfo{Protocol: "NVMe"},
		RotationRate:      &zero,
		Raw:               map[string][]byte{RawIdentify: identify, RawHealth: health},
	}

	n := &smart.NvmeHealth{
		CriticalWarning:         int(health[0]),
		Temperature:             int(binary.LittleEndian.Uint16(health[1:])) - 273,
		AvailableSpare:          int(health[3]),
		AvailableSpareThreshold: int(health[4]),
		PercentageUsed:          int(health[5]),
		DataUnitsRead:           u128(health, 32),
		DataUnitsWritten:        u128(health, 48),
		PowerCycles:             u128(health, 112),
		PowerOnHours:            u128(health, 128),
		UnsafeShutdowns:         u128(health, 144),
		MediaErrors:             u128(health, 160),
		NumErrLogEntries:        u128(health, 176),
		WarningTempMinutes:      u32(health, 192),
		CriticalTempMinutes:     u32(health, 196),
		ThermalTransitions1:     u32(health, 216),
		ThermalTransitions2:     u32(health, 220),
		ThermalSeconds1:         u32(health, 224),
		ThermalSeconds2:         u32(health, 228),
	}
	for i := 0; i < 8; i++ { // temperature sensors 1–8 in kelvin, 0 = not implemented
		if k := binary.LittleEndian.Uint16(health[200+2*i:]); k != 0 {
			n.TempSensors = append(n.TempSensors, int(k)-273)
		}
	}
	d.NvmeLog = n
	d.SmartStatus = &smart.Status{Passed: n.CriticalWarning == 0}
	if n.Temperature > -273 { // 0 K = not reported
		d.Temperature = &smart.Temperature{Current: n.Temperature}
	}
	d.PowerOnTime = &smart.PowerOnTime{Hours: n.PowerOnHours}
	cycles := n.PowerCycles
	d.PowerCycleCount = &cycles
	return d, nil
}
