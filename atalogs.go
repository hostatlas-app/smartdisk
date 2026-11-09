// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

// Additional ATA logs used to cross-check SMART values:
//   - Device Statistics (log 0x04, ACS): an independent copy of power-on
//     hours, power cycles, temperatures and error counters.
//   - Seagate FARM (log 0xA6): vendor reliability log that SMART reset tools
//     leave untouched – it reveals the true power-on hours of "refurbished"
//     drives sold as new.

import (
	"encoding/binary"
	"fmt"
	"regexp"
	"strings"
)

// DevStats holds the decoded Device Statistics pages we use (nil = absent).
type DevStats struct {
	PowerOnHours          *int64 `json:"power_on_hours,omitempty"`
	PowerOnResets         *int64 `json:"power_on_resets,omitempty"`
	LogicalSectorsWritten *int64 `json:"logical_sectors_written,omitempty"`
	LogicalSectorsRead    *int64 `json:"logical_sectors_read,omitempty"`
	SpindleHours          *int64 `json:"spindle_motor_power_on_hours,omitempty"`
	HeadFlyingHours       *int64 `json:"head_flying_hours,omitempty"`
	HeadLoadEvents        *int64 `json:"head_load_events,omitempty"`
	ReallocatedSectors    *int64 `json:"reallocated_logical_sectors,omitempty"`
	ReportedUncorrectable *int64 `json:"reported_uncorrectable_errors,omitempty"`
	CurrentTemp           *int64 `json:"current_temperature_c,omitempty"`
	HighestTemp           *int64 `json:"highest_temperature_c,omitempty"`
	LowestTemp            *int64 `json:"lowest_temperature_c,omitempty"`
	OverTempMinutes       *int64 `json:"time_in_over_temperature_min,omitempty"`
	MaxOperatingTemp      *int64 `json:"specified_max_operating_temperature_c,omitempty"`
	EnduranceUsedPercent  *int64 `json:"percentage_used_endurance,omitempty"`
}

// FarmInfo holds the parts of the Seagate FARM log we use.
type FarmInfo struct {
	PowerOnHours    int64  `json:"power_on_hours"`
	SpindleHours    int64  `json:"spindle_power_on_hours"`
	HeadFlightHours int64  `json:"head_flight_hours"`
	PowerCycles     int64  `json:"power_cycle_count"`
	Serial          string `json:"serial_number"`
	Recording       string `json:"recording,omitempty"` // SMR or CMR
	Assembled       string `json:"date_of_assembly,omitempty"`
}

// devstatPages are the Device Statistics pages that are read when supported.
var devstatPages = []int{1, 3, 4, 5, 7}

// devstatValue decodes one 8-byte statistic: byte 7 holds the flags
// (0x80 supported, 0x40 value valid), the value sits in the low bytes.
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
	if size < 0 { // signed byte (temperatures)
		v = int64(int8(e[0]))
	} else {
		for i := size - 1; i >= 0; i-- {
			v = v<<8 | int64(e[i])
		}
	}
	return &v
}

// parseDevStats decodes Device Statistics pages (key = page number).
func parseDevStats(pages map[int][]byte) *DevStats {
	d := &DevStats{}
	ok := func(p int) []byte {
		b := pages[p]
		// Page header: revision (bytes 0-1, must be 1), page number (byte 2).
		if len(b) < 512 || binary.LittleEndian.Uint16(b) != 1 || int(b[2]) != p {
			return nil
		}
		return b
	}
	if p := ok(1); p != nil { // General Statistics
		d.PowerOnResets = devstatValue(p, 1, 4)
		d.PowerOnHours = devstatValue(p, 2, 4)
		d.LogicalSectorsWritten = devstatValue(p, 3, 6)
		d.LogicalSectorsRead = devstatValue(p, 5, 6)
	}
	if p := ok(3); p != nil { // Rotating Media Statistics
		d.SpindleHours = devstatValue(p, 1, 4)
		d.HeadFlyingHours = devstatValue(p, 2, 4)
		d.HeadLoadEvents = devstatValue(p, 3, 4)
		d.ReallocatedSectors = devstatValue(p, 4, 4)
	}
	if p := ok(4); p != nil { // General Errors Statistics
		d.ReportedUncorrectable = devstatValue(p, 1, 4)
	}
	if p := ok(5); p != nil { // Temperature Statistics
		d.CurrentTemp = devstatValue(p, 1, -1)
		d.HighestTemp = devstatValue(p, 4, -1)
		d.LowestTemp = devstatValue(p, 5, -1)
		d.OverTempMinutes = devstatValue(p, 10, 4)
		d.MaxOperatingTemp = devstatValue(p, 11, -1)
	}
	if p := ok(7); p != nil { // Solid State Device Statistics
		d.EnduranceUsedPercent = devstatValue(p, 1, 1)
	}
	if *d == (DevStats{}) {
		return nil
	}
	return d
}

// supportedDevstatPages reads the page list from Device Statistics page 0.
func supportedDevstatPages(page0 []byte) map[int]bool {
	set := map[int]bool{}
	if len(page0) < 512 || page0[2] != 0 {
		return set
	}
	n := int(page0[8])
	for i := 0; i < n && 9+i < len(page0); i++ {
		set[int(page0[9+i])] = true
	}
	return set
}

// ---- Seagate FARM ---------------------------------------------------------------

const farmSignature = 0x00004641524D4552 // "FARMER"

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

func farmSwap(v uint64) uint64 {
	return (v&0x0000FFFF0000FFFF)<<16 | (v&0xFFFF0000FFFF0000)>>16
}

// farmASCII renders a FARM text field (big-endian, printable bytes only).
func farmASCII(v uint64) string {
	var b strings.Builder
	for i := 7; i >= 0; i-- {
		if c := byte(v >> (uint(i) * 8)); c >= 32 && c < 127 {
			b.WriteByte(c)
		}
	}
	return b.String()
}

// parseFarm decodes FARM page 0 (header) and page 1 (drive information).
func parseFarm(header, info []byte) *FarmInfo {
	if sig, ok := farmField(header, 0); !ok || sig != farmSignature {
		return nil
	}
	get := func(i int) int64 {
		v, _ := farmField(info, i)
		return int64(v)
	}
	if n, _ := farmField(info, 0); n != 1 { // page number
		return nil
	}
	f := &FarmInfo{
		PowerOnHours:    get(19),
		SpindleHours:    get(20),
		HeadFlightHours: get(21),
		PowerCycles:     get(23),
	}
	s1, _ := farmField(info, 2)
	s2, _ := farmField(info, 3)
	// Same order as smartmontools: first half, then second half, each word-swapped.
	f.Serial = strings.TrimSpace(farmASCII(farmSwap(s1)) + farmASCII(farmSwap(s2)))
	if rt, ok := farmField(info, 42); ok {
		f.Recording = map[uint64]string{1: "SMR", 2: "CMR"}[rt&3]
	}
	if d, ok := farmField(info, 45); ok {
		// ASCII "YYWW", stored in byte order.
		var raw [8]byte
		binary.LittleEndian.PutUint64(raw[:], d)
		s := strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, string(raw[:]))
		if len(s) == 4 {
			f.Assembled = fmt.Sprintf("20%s, week %s", s[:2], s[2:])
		}
	}
	return f
}

var seagateModelRe = regexp.MustCompile(`^ST[0-9]{3,5}[A-Z]{2}[A-Z0-9]{3,5}(-.*)?$`)

func isSeagate(model, family string) bool {
	return strings.HasPrefix(family, "Seagate") || seagateModelRe.MatchString(model)
}

// ---- reading -----------------------------------------------------------------------

// gplReader reads General Purpose logs (READ LOG EXT); count is in sectors.
type gplReader func(addr byte, page uint16, count int) ([]byte, error)

// collectExtraLogs reads Device Statistics and, for Seagate drives, FARM
// through a GPL reader into logs (raw sectors). Failures are silent: these
// logs are optional and many bridges or drives do not support them.
func collectExtraLogs(read gplReader, model, family string, logs map[string][]byte) {
	dir, err := read(0x00, 0, 1) // GPL directory: word N = pages of log N
	if err != nil || len(dir) < 512 {
		return
	}
	pagesOf := func(log int) int { return int(binary.LittleEndian.Uint16(dir[log*2:])) }

	if n := pagesOf(0x04); n > 0 {
		if p0, err := read(0x04, 0, 1); err == nil {
			logs["ata_devstat_page_0"] = p0
			supported := supportedDevstatPages(p0)
			for _, p := range devstatPages {
				if supported[p] && p < n {
					if b, err := read(0x04, uint16(p), 1); err == nil {
						logs[fmt.Sprintf("ata_devstat_page_%d", p)] = b
					}
				}
			}
		}
	}
	if n := pagesOf(0xA6); n >= 6 && isSeagate(model, family) {
		perPage := uint16(n / 6) // FARM has six pages of equal size
		if h, err := read(0xA6, 0, 1); err == nil {
			if info, err := read(0xA6, perPage, 1); err == nil {
				logs["seagate_farm_page_0"] = h
				logs["seagate_farm_page_1"] = info
			}
		}
	}
}

// splitSMARTDevstat stores a SMART READ LOG of log 0x04 (pages 0..n-1, as
// returned by IOKit's SMARTReadLogAtAddress) page by page into logs.
func splitSMARTDevstat(b []byte, logs map[string][]byte) {
	for p := 0; (p+1)*512 <= len(b); p++ {
		page := b[p*512 : (p+1)*512]
		if binary.LittleEndian.Uint16(page) != 1 || int(page[2]) != p {
			continue
		}
		logs[fmt.Sprintf("ata_devstat_page_%d", p)] = page
	}
}

// parseExtraLogs decodes what collectExtraLogs / splitSMARTDevstat stored.
func parseExtraLogs(logs map[string][]byte) (*DevStats, *FarmInfo) {
	pages := map[int][]byte{}
	for _, p := range devstatPages {
		if b, ok := logs[fmt.Sprintf("ata_devstat_page_%d", p)]; ok {
			pages[p] = b
		}
	}
	var farm *FarmInfo
	if h, ok := logs["seagate_farm_page_0"]; ok {
		farm = parseFarm(h, logs["seagate_farm_page_1"])
	}
	return parseDevStats(pages), farm
}
