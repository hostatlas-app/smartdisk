// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package ata

// Cross-check logs:
//   - Device Statistics (log 0x04, ACS): an independent copy of power-on
//     hours, power cycles, temperatures and error counters.
//   - Seagate FARM (log 0xA6): vendor reliability log that SMART reset tools
//     leave untouched – it reveals the true hours of drives sold as new.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// DevStatPages are the Device Statistics pages smartdisk reads when supported.
var DevStatPages = []int{1, 3, 4, 5, 7}

// DevStatKey is the Raw/Logs key of a Device Statistics page.
func DevStatKey(page int) string { return fmt.Sprintf("ata_devstat_page_%d", page) }

// Logs keys of the two FARM pages smartdisk uses.
const (
	FarmHeaderKey = "seagate_farm_page_0"
	FarmInfoKey   = "seagate_farm_page_1"
)

// devstatValue decodes one 8-byte statistic: byte 7 holds the flags
// (0x80 supported, 0x40 value valid), the value sits in the low bytes.
// size < 0 means a signed byte (temperatures).
func devstatValue(page []byte, index, size int) *int64 {
	off := index * 8
	if len(page) < off+8 {
		return nil
	}
	e := page[off : off+8]
	if e[7]&0xC0 != 0xC0 {
		return nil
	}
	var v int64
	if size < 0 {
		v = int64(int8(e[0])) //nolint:gosec // G115: deliberate two's-complement reinterpretation of a signed byte
	} else {
		for i := size - 1; i >= 0; i-- {
			v = v<<8 | int64(e[i])
		}
	}
	return &v
}

// validDevStatPage checks the page header: revision 1 and the page number.
func validDevStatPage(b []byte, page int) bool {
	return len(b) >= SectorSize && binary.LittleEndian.Uint16(b) == 1 && int(b[2]) == page
}

// ParseDevStats decodes Device Statistics pages (key = page number); nil if
// none of the statistics smartdisk uses is present.
func ParseDevStats(pages map[int][]byte) *smart.DevStats {
	d := &smart.DevStats{}
	page := func(p int) []byte {
		if b := pages[p]; validDevStatPage(b, p) {
			return b
		}
		return nil
	}
	if p := page(1); p != nil { // General Statistics
		d.PowerOnResets = devstatValue(p, 1, 4)
		d.PowerOnHours = devstatValue(p, 2, 4)
		d.LogicalSectorsWritten = devstatValue(p, 3, 6)
		d.LogicalSectorsRead = devstatValue(p, 5, 6)
	}
	if p := page(3); p != nil { // Rotating Media Statistics
		d.SpindleHours = devstatValue(p, 1, 4)
		d.HeadFlyingHours = devstatValue(p, 2, 4)
		d.HeadLoadEvents = devstatValue(p, 3, 4)
		d.ReallocatedSectors = devstatValue(p, 4, 4)
	}
	if p := page(4); p != nil { // General Errors Statistics
		d.ReportedUncorrectable = devstatValue(p, 1, 4)
	}
	if p := page(5); p != nil { // Temperature Statistics
		d.CurrentTemp = devstatValue(p, 1, -1)
		d.HighestTemp = devstatValue(p, 4, -1)
		d.LowestTemp = devstatValue(p, 5, -1)
		d.OverTempMinutes = devstatValue(p, 10, 4)
		d.MaxOperatingTemp = devstatValue(p, 11, -1)
	}
	if p := page(7); p != nil { // Solid State Device Statistics
		d.EnduranceUsedPercent = devstatValue(p, 1, 1)
	}
	if *d == (smart.DevStats{}) {
		return nil
	}
	return d
}

// SupportedDevStatPages reads the page list from Device Statistics page 0.
func SupportedDevStatPages(page0 []byte) map[int]bool {
	set := map[int]bool{}
	if !validDevStatPage(page0, 0) {
		return set
	}
	n := int(page0[8])
	for i := 0; i < n && 9+i < len(page0); i++ {
		set[int(page0[9+i])] = true
	}
	return set
}

// ---- Seagate FARM ---------------------------------------------------------------

// FarmSignature is the value of the first FARM field ("FARMER").
const FarmSignature = 0x00004641524D4552

// farmField returns FARM attribute i of a page; only values flagged as
// supported and valid (top byte 0xC0) count.
func farmField(page []byte, i int) (uint64, bool) {
	if len(page) < (i+1)*8 {
		return 0, false
	}
	v := binary.LittleEndian.Uint64(page[i*8:])
	if v>>56 != 0xC0 {
		return 0, false
	}
	return v & 0x00FFFFFFFFFFFFFF, true
}

// FarmSwap swaps the 16-bit halves of each 32-bit word (FARM text encoding).
func FarmSwap(v uint64) uint64 {
	return (v&0x0000FFFF0000FFFF)<<16 | (v&0xFFFF0000FFFF0000)>>16
}

// farmASCII renders a FARM text field (big-endian, printable bytes only).
func farmASCII(v uint64) string {
	var b strings.Builder
	for i := 7; i >= 0; i-- {
		if c := byte(v >> (uint(i) * 8)); c >= 32 && c < 127 { //nolint:gosec // G115: extracting one byte is the intent
			b.WriteByte(c)
		}
	}
	return b.String()
}

// ParseFarm decodes FARM page 0 (header) and page 1 (drive information);
// nil unless the signature and page number are right.
func ParseFarm(header, info []byte) *smart.Farm {
	if sig, ok := farmField(header, 0); !ok || sig != FarmSignature {
		return nil
	}
	if n, _ := farmField(info, 0); n != 1 {
		return nil
	}
	get := func(i int) int64 {
		v, _ := farmField(info, i)
		return int64(v) //nolint:gosec // G115: farmField returns the 56-bit value with the top byte stripped
	}
	f := &smart.Farm{
		PowerOnHours:    get(19),
		SpindleHours:    get(20),
		HeadFlightHours: get(21),
		PowerCycles:     get(23),
	}
	s1, _ := farmField(info, 2)
	s2, _ := farmField(info, 3)
	// Same order as smartmontools: first half, then second half, each word-swapped.
	f.Serial = strings.TrimSpace(farmASCII(FarmSwap(s1)) + farmASCII(FarmSwap(s2)))
	if rt, ok := farmField(info, 42); ok {
		f.Recording = map[uint64]string{1: "SMR", 2: "CMR"}[rt&3]
	}
	if d, ok := farmField(info, 45); ok {
		// ASCII "YYWW", stored in byte order.
		var raw [8]byte
		binary.LittleEndian.PutUint64(raw[:], d)
		digits := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, string(raw[:]))
		if len(digits) == 4 {
			f.Assembled = fmt.Sprintf("20%s, week %s", digits[:2], digits[2:])
		}
	}
	return f
}

var seagateModelRe = regexp.MustCompile(`^ST[0-9]{3,5}[A-Z]{2}[A-Z0-9]{3,5}(-.*)?$`)

// IsSeagate reports whether a drive is a Seagate (only those have FARM).
func IsSeagate(model, family string) bool {
	return strings.HasPrefix(family, "Seagate") || seagateModelRe.MatchString(model)
}

// ---- reading -----------------------------------------------------------------------

// GPLReader reads General Purpose logs (READ LOG EXT); count is in sectors.
type GPLReader func(addr byte, page uint16, count int) ([]byte, error)

// CollectExtraLogs reads Device Statistics, the extended error log and, for
// Seagate drives, FARM through a GPL reader into logs. Failures are silent: these logs are
// optional and many bridges or drives do not support them.
//
// Why a read failed goes to failed (by raw-sector name), so a saved report
// shows it; the directory itself is kept as RawLogDirectory.
func CollectExtraLogs(read GPLReader, model, family string, logs map[string][]byte, failed map[string]string) {
	dir, err := read(LogDirectory, 0, 1) // GPL directory: word N = pages of log N
	if err != nil || len(dir) < SectorSize {
		if err == nil {
			err = errors.New("short read")
		}
		failed[RawLogDirectory] = err.Error()
		failed[RawExtErrorLog] = "the log directory could not be read"
		return
	}
	logs[RawLogDirectory] = dir
	pagesOf := func(log int) int { return int(binary.LittleEndian.Uint16(dir[log*2:])) }

	if n := pagesOf(LogDevStats); n > 0 {
		if p0, err := read(LogDevStats, 0, 1); err == nil {
			logs[DevStatKey(0)] = p0
			supported := SupportedDevStatPages(p0)
			for _, p := range DevStatPages {
				if supported[p] && p < n {
					if b, err := read(LogDevStats, uint16(p), 1); err == nil { //nolint:gosec // G115: p is one of DevStatPages (≤ 7)
						logs[DevStatKey(p)] = b
					}
				}
			}
		}
	}
	if n := pagesOf(LogExtError); n > 0 {
		// All pages in one read; bridges that refuse long reads get page 0.
		if b, err := read(LogExtError, 0, min(n, MaxExtErrorPages)); err == nil && len(b) >= SectorSize {
			logs[RawExtErrorLog] = b
		} else if b, err := read(LogExtError, 0, 1); err == nil && len(b) >= SectorSize {
			logs[RawExtErrorLog] = b
		} else if err != nil {
			failed[RawExtErrorLog] = err.Error()
		} else {
			failed[RawExtErrorLog] = "short read"
		}
	} else {
		failed[RawExtErrorLog] = "not in the drive's log directory"
	}
	if n := pagesOf(LogSeagateFARM); n >= 6 && IsSeagate(model, family) {
		perPage := uint16(n / 6) //nolint:gosec // G115: n comes from a uint16 directory word; FARM has six pages of equal size
		if h, err := read(LogSeagateFARM, 0, 1); err == nil {
			if info, err := read(LogSeagateFARM, perPage, 1); err == nil {
				logs[FarmHeaderKey] = h
				logs[FarmInfoKey] = info
			}
		}
	}
}

// SplitSMARTDevStats stores a SMART READ LOG of log 0x04 (pages 0..n-1 in one
// buffer, as IOKit returns it) page by page into logs.
func SplitSMARTDevStats(b []byte, logs map[string][]byte) {
	for p := 0; (p+1)*SectorSize <= len(b); p++ {
		if page := b[p*SectorSize : (p+1)*SectorSize]; validDevStatPage(page, p) {
			logs[DevStatKey(p)] = page
		}
	}
}

// ParseExtraLogs decodes what CollectExtraLogs / SplitSMARTDevStats stored.
func ParseExtraLogs(logs map[string][]byte) (*smart.DevStats, *smart.Farm) {
	pages := map[int][]byte{}
	for _, p := range DevStatPages {
		if b, ok := logs[DevStatKey(p)]; ok {
			pages[p] = b
		}
	}
	var farm *smart.Farm
	if h, ok := logs[FarmHeaderKey]; ok {
		farm = ParseFarm(h, logs[FarmInfoKey])
	}
	return ParseDevStats(pages), farm
}
