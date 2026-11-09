// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"os"
	"regexp"
	"strconv"
	"strings"
)

// drivedb.h from smartmontools is read at runtime (it is data, not linked
// code). We only use the "-v ID,FORMAT[,NAME]" attribute presets: the
// DEFAULT entry provides standard names/raw formats, model entries override.

var drivedbPaths = []string{
	"/opt/homebrew/share/smartmontools/drivedb.h",
	"/usr/local/share/smartmontools/drivedb.h",
	"/opt/local/share/smartmontools/drivedb.h",
}

type attrDef struct {
	Format string // raw48, raw16(raw16), tempminmax, minutes …
	Name   string
}

type driveEntry struct {
	family, model, firmware, warning, presets string
	modelRe, firmwareRe                       *regexp.Regexp
}

type driveDB struct {
	defaults map[int]attrDef
	entries  []driveEntry
}

// fallbackAttrs is used when drivedb.h is not available.
var fallbackAttrs = map[int]attrDef{
	1: {"raw48", "Raw_Read_Error_Rate"}, 3: {"raw16(avg16)", "Spin_Up_Time"}, 4: {"raw48", "Start_Stop_Count"},
	5: {"raw16(raw16)", "Reallocated_Sector_Ct"}, 7: {"raw48", "Seek_Error_Rate"}, 9: {"raw24(raw8)", "Power_On_Hours"},
	10: {"raw48", "Spin_Retry_Count"}, 12: {"raw48", "Power_Cycle_Count"}, 187: {"raw48", "Reported_Uncorrect"},
	188: {"raw48", "Command_Timeout"}, 190: {"tempminmax", "Airflow_Temperature_Cel"}, 192: {"raw48", "Power-Off_Retract_Count"},
	193: {"raw48", "Load_Cycle_Count"}, 194: {"tempminmax", "Temperature_Celsius"}, 196: {"raw16(raw16)", "Reallocated_Event_Count"},
	197: {"raw48", "Current_Pending_Sector"}, 198: {"raw48", "Offline_Uncorrectable"}, 199: {"raw48", "UDMA_CRC_Error_Count"},
	200: {"raw48", "Multi_Zone_Error_Rate"}, 241: {"raw48", "Total_LBAs_Written"}, 242: {"raw48", "Total_LBAs_Read"},
}

func loadDriveDB() *driveDB {
	db := &driveDB{defaults: map[int]attrDef{}}
	for k, v := range fallbackAttrs {
		db.defaults[k] = v
	}
	for _, p := range drivedbPaths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, e := range parseDriveDB(string(data)) {
			if e.family == "DEFAULT" {
				applyPresets(db.defaults, e.presets)
				continue
			}
			if strings.HasPrefix(e.family, "USB:") || strings.HasPrefix(e.family, "VERSION") {
				continue
			}
			re, err := regexp.Compile("^(?:" + e.model + ")$")
			if err != nil {
				continue // POSIX feature Go's regexp does not support
			}
			e.modelRe = re
			if e.firmware != "" {
				e.firmwareRe, _ = regexp.Compile("^(?:" + e.firmware + ")$")
			}
			db.entries = append(db.entries, e)
		}
		break
	}
	return db
}

// lookup returns the attribute definitions, family name and known-issue
// warning (e.g. a firmware bug) for a model.
func (db *driveDB) lookup(model, firmware string) (map[int]attrDef, string, string) {
	defs := map[int]attrDef{}
	for k, v := range db.defaults {
		defs[k] = v
	}
	for _, e := range db.entries {
		if !e.modelRe.MatchString(model) || (e.firmwareRe != nil && !e.firmwareRe.MatchString(firmware)) {
			continue
		}
		applyPresets(defs, e.presets)
		return defs, e.family, strings.TrimSpace(e.warning)
	}
	return defs, "", ""
}

var presetRe = regexp.MustCompile(`-v\s+(\d+),([^\s,]+)(?:,([^\s,]+))?`)

func applyPresets(defs map[int]attrDef, presets string) {
	for _, m := range presetRe.FindAllStringSubmatch(presets, -1) {
		id, _ := strconv.Atoi(m[1])
		format := m[2]
		if i := strings.IndexByte(format, ':'); i >= 0 { // byte-order suffix
			format = format[:i]
		}
		name := m[3]
		if name == "" || name == "HDD" || name == "SSD" {
			name = defs[id].Name
		}
		defs[id] = attrDef{Format: format, Name: name}
	}
}

// parseDriveDB extracts { "a", "b", "c", "d", "e" } entries from the C source,
// concatenating adjacent string literals and skipping comments.
func parseDriveDB(src string) []driveEntry {
	var out []driveEntry
	var fields []string
	var cur strings.Builder
	inEntry, haveStr := false, false
	for i := 0; i < len(src); i++ {
		c := src[i]
		switch {
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return out
			}
			i += end + 3
		case c == '"':
			for i++; i < len(src) && src[i] != '"'; i++ {
				if src[i] == '\\' && i+1 < len(src) {
					i++
				}
				cur.WriteByte(src[i])
			}
			haveStr = true
		case !inEntry && c == '{':
			inEntry, fields, haveStr = true, nil, false
			cur.Reset()
		case inEntry && c == ',':
			if haveStr {
				fields = append(fields, cur.String())
			}
			cur.Reset()
			haveStr = false
		case inEntry && c == '}':
			if haveStr {
				fields = append(fields, cur.String())
			}
			if len(fields) == 5 {
				out = append(out, driveEntry{family: fields[0], model: fields[1], firmware: fields[2], warning: fields[3], presets: fields[4]})
			}
			inEntry = false
			cur.Reset()
			haveStr = false
		}
	}
	return out
}

// rawValue interprets the 6 raw bytes (plus the reserved byte for 56-bit
// formats) according to a drivedb raw format. It returns the numeric value
// used for evaluation and a display string.
func rawValue(raw [7]byte, format string) (int64, string) {
	le := func(from, n int) int64 {
		var v int64
		for i := n - 1; i >= 0; i-- {
			v = v<<8 | int64(raw[from+i])
		}
		return v
	}
	r48 := le(0, 6)
	base, extra, _ := strings.Cut(format, "(")
	extra = strings.TrimSuffix(extra, ")")

	switch base {
	case "raw8":
		return int64(raw[0]), strconv.FormatInt(int64(raw[0]), 10)
	case "raw16", "raw24", "raw32":
		bits, _ := strconv.Atoi(base[3:])
		v := le(0, bits/8)
		s := strconv.FormatInt(v, 10)
		if rest := r48 >> bits; rest != 0 && extra != "" {
			s += " (" + restString(raw, bits/8, extra) + ")"
		}
		return v, s
	case "raw56":
		v := le(0, 7)
		return v, strconv.FormatInt(v, 10)
	case "hex48":
		return r48, "0x" + strings.ToUpper(strconv.FormatInt(r48, 16))
	case "tempminmax":
		t := int64(raw[0])
		s := strconv.FormatInt(t, 10)
		lo, hi := raw[2], raw[4]
		if lo != 0 || hi != 0 {
			if lo > hi { // some vendors store max first
				lo, hi = hi, lo
			}
			s += " (Min/Max " + strconv.Itoa(int(lo)) + "/" + strconv.Itoa(int(hi)) + ")"
		}
		return t, s
	case "temp10x":
		return le(0, 2) / 10, strconv.FormatInt(le(0, 2)/10, 10)
	case "minutes", "min2hour":
		return r48 / 60, strconv.FormatInt(r48/60, 10) + "h+" + strconv.FormatInt(r48%60, 10) + "m"
	case "halfminutes", "halfmin2hour":
		return r48 / 120, strconv.FormatInt(r48/120, 10) + "h+" + strconv.FormatInt((r48/2)%60, 10) + "m"
	case "seconds", "sec2hour":
		return r48 / 3600, strconv.FormatInt(r48/3600, 10) + "h+" + strconv.FormatInt((r48/60)%60, 10) + "m"
	case "msec24hour32":
		h := le(0, 4)
		return h, strconv.FormatInt(h, 10) + "h"
	}
	return r48, strconv.FormatInt(r48, 10)
}

// restString formats the bytes above the primary value, e.g. raw16(avg16).
func restString(raw [7]byte, from int, extra string) string {
	if strings.HasPrefix(extra, "avg") { // e.g. raw16(avg16): current (average)
		return "avg " + strconv.Itoa(int(raw[from])|int(raw[from+1])<<8)
	}
	var parts []string
	step := 2
	if strings.HasSuffix(extra, "8") {
		step = 1
	}
	for i := from; i+step <= 6; i += step {
		v := int64(raw[i])
		if step == 2 {
			v |= int64(raw[i+1]) << 8
		}
		parts = append(parts, strconv.FormatInt(v, 10))
	}
	return strings.Join(parts, " ")
}
