// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package ata

// The ATA error logs (ACS-3 A.14 and A.4): what the drive recorded about
// commands that ended with an error – the command, the registers it ended
// with and the commands just before it.
//
//   - Summary SMART error log (0x01, SMART READ LOG): one sector, the last
//     five errors, 28-bit addresses.
//   - Extended comprehensive SMART error log (0x03, READ LOG EXT): four
//     errors per sector, 48-bit addresses; drives keep a few to hundreds.

import (
	"encoding/binary"
	"fmt"
	"slices"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// LogExtError is the extended comprehensive SMART error log.
const LogExtError = 0x03

// RawExtErrorLog is the Logs/Raw key of the extended error log's sectors.
const RawExtErrorLog = "ata_ext_error_log"

// MaxExtErrorPages bounds how much of the extended error log is read
// (4 entries per page).
const MaxExtErrorPages = 16

const (
	summaryEntries   = 5
	summaryEntrySize = 90
	extEntriesPerPg  = 4
	extEntrySize     = 124
)

// ParseSummaryErrorLog decodes the summary SMART error log (one sector with
// a valid checksum); entries newest first.
func ParseSummaryErrorLog(b []byte) smart.ErrorTable {
	if !ChecksumOK(b) {
		return smart.ErrorTable{}
	}
	t := smart.ErrorTable{Count: int(binary.LittleEndian.Uint16(b[452:]))}
	newest := int(b[1]) // 1…5, 0: empty
	if newest < 1 || newest > summaryEntries {
		return t
	}
	for i := range summaryEntries {
		slot := (newest - 1 - i + summaryEntries) % summaryEntries
		e := b[2+slot*summaryEntrySize : 2+(slot+1)*summaryEntrySize]
		if allZero(e) {
			continue
		}
		entry := smart.ErrorEntry{ErrorNumber: t.Count - i}
		for c := range 5 {
			r := e[c*12 : c*12+12]
			if allZero(r) {
				continue
			}
			cmd := smart.CommandRegisters{
				DeviceControl: int(r[0]), Features: int(r[1]), Count: int(r[2]),
				LBA:    lba28(r[3], r[4], r[5], r[6]),
				Device: int(r[6]), Command: int(r[7]),
			}
			entry.PreviousCommands = append(entry.PreviousCommands, smart.ErrorCommand{
				Registers: cmd, PowerupMilliseconds: int64(binary.LittleEndian.Uint32(r[8:])), CommandName: CommandName(cmd),
			})
		}
		x := e[60:]
		entry.CompletionRegisters = smart.ErrorRegisters{
			Error: int(x[1]), Count: int(x[2]), LBA: lba28(x[3], x[4], x[5], x[6]), Device: int(x[6]), Status: int(x[7]),
		}
		entry.ErrorDescription = errorDescription(entry.CompletionRegisters, x[27])
		entry.LifetimeHours = int64(binary.LittleEndian.Uint16(x[28:]))
		t.Table = append(t.Table, entry)
	}
	return t
}

// ParseExtErrorLog decodes the extended comprehensive SMART error log
// (consecutive sectors from page 0; the first must have a valid checksum,
// later ones that don't are ignored); entries newest first.
func ParseExtErrorLog(b []byte) smart.ErrorTable {
	if len(b) < SectorSize || !ChecksumOK(b[:SectorSize]) {
		return smart.ErrorTable{}
	}
	t := smart.ErrorTable{Count: int(binary.LittleEndian.Uint16(b[500:]))}
	type slot struct {
		index int // 1-based position across all pages
		e     []byte
	}
	var slots []slot
	for p := 0; (p+1)*SectorSize <= len(b); p++ {
		page := b[p*SectorSize : (p+1)*SectorSize]
		if p > 0 && !ChecksumOK(page) {
			break
		}
		for i := range extEntriesPerPg {
			slots = append(slots, slot{p*extEntriesPerPg + i + 1, page[4+i*extEntrySize : 4+(i+1)*extEntrySize]})
		}
	}
	newest := int(binary.LittleEndian.Uint16(b[2:])) // 1…n, 0: empty
	if newest < 1 || newest > len(slots) {
		return t
	}
	n := len(slots)
	for i := range n {
		s := slots[(newest-1-i+n)%n]
		if allZero(s.e) {
			continue
		}
		e := s.e
		entry := smart.ErrorEntry{ErrorNumber: t.Count - i}
		for c := range 5 {
			r := e[c*18 : c*18+18]
			if allZero(r) {
				continue
			}
			cmd := smart.CommandRegisters{
				DeviceControl: int(r[0]),
				Features:      int(r[1]) | int(r[2])<<8,
				Count:         int(r[3]) | int(r[4])<<8,
				LBA:           lba48(r[5], r[7], r[9], r[6], r[8], r[10]),
				Device:        int(r[11]),
				Command:       int(r[12]),
			}
			entry.PreviousCommands = append(entry.PreviousCommands, smart.ErrorCommand{
				Registers: cmd, PowerupMilliseconds: int64(binary.LittleEndian.Uint32(r[14:])), CommandName: CommandName(cmd),
			})
		}
		x := e[90:]
		entry.CompletionRegisters = smart.ErrorRegisters{
			Error: int(x[1]), Count: int(x[2]) | int(x[3])<<8,
			LBA:    lba48(x[4], x[6], x[8], x[5], x[7], x[9]),
			Device: int(x[10]), Status: int(x[11]),
		}
		entry.ErrorDescription = errorDescription(entry.CompletionRegisters, x[31])
		entry.LifetimeHours = int64(binary.LittleEndian.Uint16(x[32:]))
		t.Table = append(t.Table, entry)
	}
	return t
}

// lba28 joins a 28-bit address; the top four bits sit in the device register.
func lba28(low, mid, high, device byte) int64 {
	return int64(low) | int64(mid)<<8 | int64(high)<<16 | int64(device&0x0F)<<24
}

// lba48 joins a 48-bit address from its bytes, lowest first.
func lba48(b0, b1, b2, b3, b4, b5 byte) int64 {
	return int64(b0) | int64(b1)<<8 | int64(b2)<<16 | int64(b3)<<24 | int64(b4)<<32 | int64(b5)<<40
}

func allZero(b []byte) bool {
	return !slices.ContainsFunc(b, func(c byte) bool { return c != 0 })
}

// errorBits name the error register's bits (ACS: ABRT, IDNF, UNC, ICRC …).
var errorBits = []struct {
	bit  byte
	name string
}{
	{0x80, "ICRC"}, {0x40, "UNC"}, {0x20, "MC"}, {0x10, "IDNF"}, {0x08, "MCR"}, {0x04, "ABRT"}, {0x02, "NM"}, {0x01, "AMNF"},
}

// errorStates are the drive's state when the error happened (low nibble).
var errorStates = map[byte]string{
	0x0: "unknown", 0x1: "sleep", 0x2: "standby", 0x3: "active or idle", 0x4: "executing SMART off-line or self-test",
}

// errorDescription reads like smartctl's: "Error: UNC at LBA = 0x… = …".
func errorDescription(r smart.ErrorRegisters, state byte) string {
	var names []string
	for _, b := range errorBits {
		if byte(r.Error)&b.bit != 0 { //nolint:gosec // G115: the error register is one byte
			names = append(names, b.name)
		}
	}
	desc := "Error"
	if len(names) > 0 {
		desc += ": " + strings.Join(names, ", ")
	}
	if byte(r.Error)&0x50 != 0 { //nolint:gosec // G115: the error register is one byte
		desc += fmt.Sprintf(" at LBA = 0x%08x = %d", r.LBA, r.LBA)
	}
	if s, ok := errorStates[state&0x0F]; ok && state&0x0F != 0 {
		desc += " (drive " + s + ")"
	}
	return desc
}

// commandNames are the ATA commands that show up in error logs.
var commandNames = map[int]string{
	0x00: "NOP", 0x06: "DATA SET MANAGEMENT", 0x10: "RECALIBRATE",
	0x20: "READ SECTOR(S)", 0x24: "READ SECTOR(S) EXT", 0x25: "READ DMA EXT", 0x27: "READ NATIVE MAX ADDRESS EXT",
	0x29: "READ MULTIPLE EXT", 0x2F: "READ LOG EXT",
	0x30: "WRITE SECTOR(S)", 0x34: "WRITE SECTOR(S) EXT", 0x35: "WRITE DMA EXT", 0x39: "WRITE MULTIPLE EXT",
	0x3D: "WRITE DMA FUA EXT", 0x3F: "WRITE LOG EXT",
	0x40: "READ VERIFY SECTOR(S)", 0x42: "READ VERIFY SECTOR(S) EXT", 0x45: "WRITE UNCORRECTABLE EXT", 0x47: "READ LOG DMA EXT",
	0x57: "WRITE LOG DMA EXT", 0x60: "READ FPDMA QUEUED", 0x61: "WRITE FPDMA QUEUED", 0x64: "SEND FPDMA QUEUED",
	0x65: "RECEIVE FPDMA QUEUED", 0x70: "SEEK", 0x90: "EXECUTE DEVICE DIAGNOSTIC", 0x91: "INITIALIZE DEVICE PARAMETERS",
	0x92: "DOWNLOAD MICROCODE", 0xB0: "SMART", 0xB1: "DEVICE CONFIGURATION", 0xC4: "READ MULTIPLE", 0xC5: "WRITE MULTIPLE",
	0xC6: "SET MULTIPLE MODE", 0xC8: "READ DMA", 0xCA: "WRITE DMA", 0xCE: "WRITE MULTIPLE FUA EXT",
	0xE0: "STANDBY IMMEDIATE", 0xE1: "IDLE IMMEDIATE", 0xE2: "STANDBY", 0xE3: "IDLE", 0xE4: "READ BUFFER",
	0xE5: "CHECK POWER MODE", 0xE6: "SLEEP", 0xE7: "FLUSH CACHE", 0xE8: "WRITE BUFFER", 0xEA: "FLUSH CACHE EXT",
	0xEC: "IDENTIFY DEVICE", 0xEF: "SET FEATURES", 0xF1: "SECURITY SET PASSWORD", 0xF2: "SECURITY UNLOCK",
	0xF5: "SECURITY FREEZE LOCK", 0xF8: "READ NATIVE MAX ADDRESS", 0xF9: "SET MAX ADDRESS",
}

// smartSubcommands are SMART's feature codes.
var smartSubcommands = map[int]string{
	0xD0: "READ DATA", 0xD1: "READ ATTRIBUTE THRESHOLDS", 0xD2: "ENABLE/DISABLE ATTRIBUTE AUTOSAVE",
	0xD4: "EXECUTE OFF-LINE IMMEDIATE", 0xD5: "READ LOG", 0xD6: "WRITE LOG", 0xD8: "ENABLE OPERATIONS",
	0xD9: "DISABLE OPERATIONS", 0xDA: "RETURN STATUS",
}

// CommandName names a logged command ("READ FPDMA QUEUED", "SMART READ DATA").
func CommandName(r smart.CommandRegisters) string {
	name, ok := commandNames[r.Command]
	if !ok {
		return fmt.Sprintf("command 0x%02x", r.Command)
	}
	if r.Command == 0xB0 {
		if sub, ok := smartSubcommands[r.Features&0xFF]; ok {
			return name + " " + sub
		}
	}
	return name
}
