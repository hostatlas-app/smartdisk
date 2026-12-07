// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package ata decodes raw ATA data – IDENTIFY DEVICE, SMART data and
// thresholds, the self-test and error logs, Device Statistics and the Seagate
// FARM log – into smartdisk's health data model. It performs no I/O.
package ata

import (
	"encoding/binary"
	"errors"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// SectorSize is the size of one ATA log/data sector.
const SectorSize = 512

// ATA command and SMART feature codes used by smartdisk.
const (
	CmdIdentify   = 0xEC
	CmdSMART      = 0xB0
	CmdReadLogExt = 0x2F

	SMARTReadData       = 0xD0
	SMARTReadThresholds = 0xD1
	SMARTExecOffline    = 0xD4
	SMARTReadLog        = 0xD5

	// SMART command signature in LBA mid/high.
	SMARTLBAMid  = 0x4F
	SMARTLBAHigh = 0xC2

	LogErrorSummary = 0x01
	LogSelfTest     = 0x06
	LogDirectory    = 0x00
	LogDevStats     = 0x04
	LogSeagateFARM  = 0xA6

	SelfTestShort    = 0x01
	SelfTestExtended = 0x02
	SelfTestAbort    = 0x7F
)

var errShort = errors.New("ata: sector shorter than 512 bytes")

// Identity is the decoded part of IDENTIFY DEVICE we use.
type Identity struct {
	Model, Serial, Firmware string
	Sectors                 uint64
	LogicalSize             int
	Rotation                *int // 0 = SSD, nil = not reported
	SataMax, SataCur        string
	SataVersion             string // "SATA 3.3"; "SATA" when the drive does not say which
	Standard                string // "ACS-3"
	FormFactor              string
	SmartSupported          bool
	SmartEnabled            bool
	Features                []smart.Feature
}

func word(b []byte, w int) uint16 { return binary.LittleEndian.Uint16(b[w*2:]) }

// ataString decodes an IDENTIFY string field (bytes swapped within words).
func ataString(b []byte, from, words int) string {
	out := make([]byte, 0, words*2)
	for w := from; w < from+words; w++ {
		out = append(out, b[w*2+1], b[w*2])
	}
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || r > 126 {
			return -1 // drop NULs and non-printable bytes of broken firmware
		}
		return r
	}, string(out)))
}

// ChecksumOK verifies an ATA sector checksum (all bytes sum to 0 mod 256).
func ChecksumOK(b []byte) bool {
	if len(b) < SectorSize {
		return false
	}
	var sum byte
	for _, c := range b[:SectorSize] {
		sum += c
	}
	return sum == 0
}

// ParseIdentify decodes an IDENTIFY DEVICE sector. A checksum is verified when
// the drive declares one (signature 0xA5 in byte 510).
func ParseIdentify(b []byte) (Identity, error) {
	if len(b) < SectorSize {
		return Identity{}, errShort
	}
	if b[510] == 0xA5 && !ChecksumOK(b) {
		return Identity{}, errors.New("ata: identify data corrupt (checksum)")
	}
	id := Identity{
		Serial:      ataString(b, 10, 10),
		Firmware:    ataString(b, 23, 4),
		Model:       ataString(b, 27, 20),
		LogicalSize: SectorSize,
	}
	if word(b, 83)&(1<<10) != 0 { // 48-bit LBA
		id.Sectors = uint64(word(b, 100)) | uint64(word(b, 101))<<16 | uint64(word(b, 102))<<32 | uint64(word(b, 103))<<48
	} else {
		id.Sectors = uint64(word(b, 60)) | uint64(word(b, 61))<<16
	}
	if w := word(b, 106); w&0xC000 == 0x4000 && w&(1<<12) != 0 {
		if size := int(uint32(word(b, 117))|uint32(word(b, 118))<<16) * 2; size >= SectorSize {
			id.LogicalSize = size
		}
	}
	switch r := int(word(b, 217)); {
	case r == 1:
		zero := 0
		id.Rotation = &zero
	case r >= 0x0401 && r < 0xFFFF:
		id.Rotation = &r
	}
	if w := word(b, 76); w != 0 && w != 0xFFFF {
		for g := uint16(3); g >= 1; g-- {
			if w&(1<<g) != 0 {
				id.SataMax = sataGen(g)
				break
			}
		}
		id.SataCur = sataGen((word(b, 77) >> 1) & 7)
		id.SataVersion = sataVersion(word(b, 222))
	}
	id.Standard = standard(word(b, 80))
	id.Features = features(b)
	id.FormFactor = formFactors[word(b, 168)&0xF]
	id.SmartSupported = word(b, 82)&1 != 0
	id.SmartEnabled = word(b, 85)&1 != 0
	return id, nil
}

// valid reports whether a word that carries the 01b signature in bits 15:14
// (words 83, 84, 87) holds real data.
func valid(w uint16) bool { return w&0xC000 == 0x4000 }

// standard names the newest ATA standard the drive claims (word 80).
func standard(w uint16) string {
	if w == 0 || w == 0xFFFF {
		return ""
	}
	for bit := len(standards) - 1; bit >= 0; bit-- {
		if w&(1<<bit) != 0 && standards[bit] != "" {
			return standards[bit]
		}
	}
	return ""
}

var standards = [...]string{
	4: "ATA/ATAPI-4", 5: "ATA/ATAPI-5", 6: "ATA/ATAPI-6", 7: "ATA/ATAPI-7",
	8: "ATA8-ACS", 9: "ACS-2", 10: "ACS-3", 11: "ACS-4", 12: "ACS-5",
}

// sataVersion names the newest SATA revision the drive claims (word 222).
func sataVersion(w uint16) string {
	if w == 0 || w == 0xFFFF || w>>12 != 1 { // 1 = serial transport
		return "SATA"
	}
	for bit := len(sataRevisions) - 1; bit >= 0; bit-- {
		if w&(1<<bit) != 0 {
			return sataRevisions[bit]
		}
	}
	return "SATA"
}

var sataRevisions = [...]string{
	"ATA8-AST", "SATA 1.0a", "SATA II Ext", "SATA 2.5", "SATA 2.6", "SATA 3.0",
	"SATA 3.1", "SATA 3.2", "SATA 3.3", "SATA 3.4", "SATA 3.5",
}

// features lists what the drive supports, in CrystalDiskInfo's order, and
// whether it is switched on where the drive says so.
func features(b []byte) []smart.Feature {
	bit := func(w, n int) bool { return word(b, w)&(1<<n) != 0 }
	// state is the on/off bit, when the word holding it is valid.
	state := func(valid bool, w, n int) *bool {
		if !valid {
			return nil
		}
		on := bit(w, n)
		return &on
	}
	cmds := valid(word(b, 83))                        // words 82–83: supported command sets
	enabled := valid(word(b, 87))                     // words 85–87: enabled command sets
	sata := word(b, 76) != 0 && word(b, 76) != 0xFFFF // words 76–79: SATA capabilities
	trim := word(b, 169) != 0xFFFF && bit(169, 0)

	out := []smart.Feature{}
	add := func(name string, supported bool, on *bool) {
		if supported {
			out = append(out, smart.Feature{Name: name, Enabled: on})
		}
	}
	add("S.M.A.R.T.", cmds && bit(82, 0), state(enabled, 85, 0))
	add("48-bit LBA", cmds && bit(83, 10), nil)
	add("APM", cmds && bit(83, 3), state(enabled, 86, 3))
	add("AAM", cmds && bit(83, 9), state(enabled, 86, 9))
	add("NCQ", sata && bit(76, 8), nil)
	add("TRIM", trim, nil)
	add("DevSleep", sata && bit(78, 8), state(sata, 79, 8))
	add("Write cache", cmds && bit(82, 5), state(enabled, 85, 5))
	add("Read look-ahead", cmds && bit(82, 6), state(enabled, 85, 6))
	return out
}

var formFactors = map[uint16]string{1: `5.25"`, 2: `3.5"`, 3: `2.5"`, 4: `1.8"`, 5: `< 1.8"`}

func sataGen(v uint16) string {
	switch v {
	case 1:
		return "1.5 Gb/s"
	case 2:
		return "3.0 Gb/s"
	case 3:
		return "6.0 Gb/s"
	}
	return ""
}
