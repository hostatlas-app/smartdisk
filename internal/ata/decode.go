// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package ata

import (
	"encoding/binary"
	"fmt"
	"maps"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// Sectors are the raw sectors read from a drive. Only Identify is required.
type Sectors struct {
	Identify    []byte
	SmartData   []byte
	Thresholds  []byte
	SelfTestLog []byte
	ErrorLog    []byte
	// Logs holds the extra cross-check logs (see CollectExtraLogs).
	Logs map[string][]byte
	// Failed says, by raw-sector name, why an optional read failed.
	Failed map[string]string
}

// Fail records why the optional read of name failed.
func (s *Sectors) Fail(name, why string) {
	if s.Failed == nil {
		s.Failed = map[string]string{}
	}
	s.Failed[name] = why
}

// Raw-sector names used in smart.Data.Raw and in cloud uploads.
const (
	RawIdentify    = "ata_identify"
	RawSmartData   = "ata_smart_data"
	RawThresholds  = "ata_smart_thresholds"
	RawSelfTestLog = "ata_selftest_log"
	RawErrorLog    = "ata_error_log"
	// RawLogDirectory is the GPL log directory: which logs the drive keeps.
	RawLogDirectory = "ata_log_directory"
)

var selfTestTypes = map[byte]string{
	0x01: "Short offline", 0x02: "Extended offline", 0x03: "Conveyance offline", 0x04: "Selective offline",
	0x7F: "Abort offline test", 0x81: "Short captive", 0x82: "Extended captive", 0x83: "Conveyance captive",
	0x84: "Selective captive",
}

// SelfTestStatusText names the 4-bit self-test status codes.
var SelfTestStatusText = [16]string{
	"Completed without error", "Aborted by host", "Interrupted (host reset)", "Fatal or unknown error",
	"Completed: unknown failure", "Completed: electrical failure", "Completed: servo/seek failure",
	"Completed: read failure", "Completed: handling damage", "Unknown status 9", "Unknown status 10",
	"Unknown status 11", "Unknown status 12", "Unknown status 13", "Unknown status 14", "Self-test in progress",
}

// Decode turns raw sectors into the health data model, the same structure
// smartctl's JSON produces. db names the attributes and interprets raw values.
func Decode(s Sectors, db *drivedb.DB) (*smart.Data, error) {
	id, err := ParseIdentify(s.Identify)
	if err != nil {
		return nil, err
	}
	d := &smart.Data{
		ModelName: id.Model, SerialNumber: id.Serial, FirmwareVersion: id.Firmware,
		Raw:              map[string][]byte{},
		Device:           smart.DeviceInfo{Protocol: "ATA"},
		UserCapacity:     smart.Capacity{Bytes: int64(id.Sectors) * int64(id.LogicalSize)}, //nolint:gosec // G115: 48-bit LBA count × ≤ 64 KiB sectors < 2^63
		LogicalBlockSize: id.LogicalSize,
		RotationRate:     id.Rotation,
		FormFactor:       smart.Named{Name: id.FormFactor},
		AtaVersion:       smart.Text{String: id.Standard},
		Features:         id.Features,
	}
	if id.SataMax != "" {
		d.SataVersion.String = id.SataVersion
		d.InterfaceSpeed = smart.InterfaceSpeed{Max: smart.Text{String: id.SataMax}, Current: smart.Text{String: id.SataCur}}
	}
	for name, b := range map[string][]byte{
		RawIdentify: s.Identify, RawSmartData: s.SmartData, RawThresholds: s.Thresholds,
		RawSelfTestLog: s.SelfTestLog, RawErrorLog: s.ErrorLog,
	} {
		if b != nil {
			d.Raw[name] = b
		}
	}
	for k, v := range s.Logs {
		d.Raw[k] = v
	}
	match := db.Lookup(id.Model, id.Firmware)
	d.ModelFamily, d.DBWarning = match.Family, match.Warning
	d.DevStats, d.Farm = ParseExtraLogs(s.Logs)

	if len(s.SmartData) >= SectorSize {
		decodeAttributes(d, s.SmartData, s.Thresholds, match.Defs)
		d.AtaSmartData = SelfTestState(s.SmartData)
	}
	if ChecksumOK(s.SelfTestLog) {
		d.AtaSmartSelfTestLog.Standard.Table = parseSelfTestLog(s.SelfTestLog)
	}
	d.AtaSmartErrorLog.Summary = ParseSummaryErrorLog(s.ErrorLog)
	d.AtaSmartErrorLog.Extended = ParseExtErrorLog(s.Logs[RawExtErrorLog])
	if len(s.Failed) > 0 {
		d.ReadErrors = maps.Clone(s.Failed)
	}
	d.ErrorLogProblem = errorLogProblem(d, s)
	return d, nil
}

// errorLogProblem explains a missing error log: which reads failed and how.
func errorLogProblem(d *smart.Data, s Sectors) string {
	if d.ErrorLogRead() {
		return ""
	}
	var why []string
	switch {
	case s.Failed[RawErrorLog] != "":
		why = append(why, "SMART READ LOG 0x01: "+s.Failed[RawErrorLog])
	case s.ErrorLog != nil:
		why = append(why, "SMART READ LOG 0x01: the sector's checksum is wrong")
	}
	switch {
	case s.Failed[RawExtErrorLog] != "":
		why = append(why, "READ LOG EXT 0x03: "+s.Failed[RawExtErrorLog])
	case s.Logs[RawExtErrorLog] != nil:
		why = append(why, "READ LOG EXT 0x03: the sector's checksum is wrong")
	}
	return strings.Join(why, "; ")
}

// decodeAttributes fills the attribute table and the values derived from it.
// Without a valid thresholds sector the overall status stays unknown.
func decodeAttributes(d *smart.Data, data, thresh []byte, defs map[int]drivedb.AttrDef) {
	thresholds := map[byte]int{}
	haveThresh := ChecksumOK(thresh)
	if haveThresh {
		for i := 0; i < 30; i++ {
			if e := thresh[2+i*12:]; e[0] != 0 {
				thresholds[e[0]] = int(e[1])
			}
		}
	}
	failing := false
	for i := 0; i < 30; i++ {
		e := data[2+i*12 : 2+i*12+12]
		if e[0] == 0 {
			continue
		}
		var raw [7]byte
		copy(raw[:], e[5:12])
		def, ok := defs[int(e[0])]
		if !ok {
			def = drivedb.AttrDef{Format: "raw48", Name: "Unknown_Attribute"}
		}
		val, str := drivedb.RawValue(raw, def.Format)
		a := smart.Attr{
			ID: int(e[0]), Name: def.Name, Value: int(e[3]), Worst: int(e[4]),
			Flags: smart.AttrFlags{Prefailure: binary.LittleEndian.Uint16(e[1:])&1 != 0},
			Raw:   smart.RawValue{Value: val, String: str},
		}
		// Thresholds 0 (never fails) and 0xFE/0xFF (special meanings) are not evaluated.
		if t, ok := thresholds[e[0]]; ok {
			a.Thresh = t
			switch {
			case t > 0 && t < 0xFE && a.Value <= t:
				a.WhenFailed = "now"
				failing = failing || a.Flags.Prefailure
			case t > 0 && t < 0xFE && a.Worst <= t:
				a.WhenFailed = "past"
			}
		}
		d.AtaSmartAttributes.Table = append(d.AtaSmartAttributes.Table, a)

		switch {
		case a.ID == 9 && strings.HasPrefix(a.Name, "Power_On") && val <= 0xFFFFFF:
			d.PowerOnTime = &smart.PowerOnTime{Hours: val}
		case a.ID == 12:
			v := val
			d.PowerCycleCount = &v
		case (a.ID == 194 || (a.ID == 190 && d.Temperature == nil)) && val > 0 && val < 100:
			d.Temperature = &smart.Temperature{Current: int(val)}
		}
	}
	if haveThresh {
		d.SmartStatus = &smart.Status{Passed: !failing}
	}
}

// parseSelfTestLog decodes the SMART self-test log, newest entry first.
func parseSelfTestLog(b []byte) []smart.SelfTest {
	latest := int(b[508]) // 1-based index of the newest entry, 0 = empty
	if latest < 1 || latest > 21 {
		return nil
	}
	var out []smart.SelfTest
	for k := 0; k < 21; k++ {
		idx := (latest - 1 - k + 21) % 21
		e := b[2+idx*24 : 2+idx*24+24]
		if e[0] == 0 && e[1] == 0 {
			continue
		}
		t := smart.SelfTest{Type: smart.Text{String: selfTestTypes[e[0]]}}
		if t.Type.String == "" {
			t.Type.String = fmt.Sprintf("type 0x%02X", e[0])
		}
		st := e[1] >> 4
		t.Status.String = SelfTestStatusText[st]
		switch {
		case st == 0:
			ok := true
			t.Status.Passed = &ok
		case st >= 3 && st <= 8:
			bad := false
			t.Status.Passed = &bad
		}
		t.LifetimeHours = int64(binary.LittleEndian.Uint16(e[2:]))
		out = append(out, t)
	}
	return out
}

// SelfTestState decodes the self-test fields of a SMART data sector:
// execution status (byte 363) and the drive's duration estimates.
func SelfTestState(data []byte) *smart.SelfTestState {
	if len(data) < SectorSize {
		return nil
	}
	st := &smart.SelfTestState{}
	b := data[363]
	st.SelfTest.Status.Value = int(b)
	st.SelfTest.Status.String = SelfTestStatusText[b>>4]
	if b>>4 == 0xF {
		rem := int(b&0xF) * 10
		st.SelfTest.Status.RemainingPercent = &rem
	}
	st.SelfTest.PollingMinutes.Short = int(data[372])
	ext := int(data[373])
	if ext == 0xFF {
		ext = int(binary.LittleEndian.Uint16(data[375:]))
	}
	st.SelfTest.PollingMinutes.Extended = ext
	return st
}
