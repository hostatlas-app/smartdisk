// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

// Package drivedb reads smartmontools' drive database (drivedb.h) at runtime
// and interprets ATA SMART raw values.
//
// drivedb.h is data, not linked code: it is parsed when smartdisk runs, so
// smartdisk does not include GPL code. Only the "-v ID,FORMAT[,NAME]" presets
// are used – the DEFAULT entry provides standard names and raw formats, model
// entries override them and may carry a known-issue warning.
package drivedb

import (
	"os"
	"regexp"
	"strconv"
	"strings"
)

// DefaultPaths are the usual install locations of drivedb.h (Homebrew on Apple
// Silicon and Intel, MacPorts).
var DefaultPaths = []string{
	"/opt/homebrew/share/smartmontools/drivedb.h",
	"/usr/local/share/smartmontools/drivedb.h",
	"/opt/local/share/smartmontools/drivedb.h",
}

// AttrDef is how one attribute is named and its raw value interpreted.
type AttrDef struct {
	Format string // raw48, raw16(raw16), tempminmax, minutes, msec24hour32 …
	Name   string
}

// Entry is one drive family from drivedb.h.
type Entry struct {
	Family, Model, Firmware, Warning, Presets string
	modelRe, firmwareRe                       *regexp.Regexp
}

// DB is a parsed drive database.
type DB struct {
	Path     string // file it was loaded from ("" = built-in table only)
	Version  string // e.g. "r5706, 2025-04-27"
	defaults map[int]AttrDef
	entries  []Entry
}

// Match is the result of a lookup.
type Match struct {
	Defs    map[int]AttrDef
	Family  string
	Warning string // known issue for this model/firmware, "" if none
}

// Fallback is used for attributes when drivedb.h is not available.
var Fallback = map[int]AttrDef{
	1: {"raw48", "Raw_Read_Error_Rate"}, 3: {"raw16(avg16)", "Spin_Up_Time"}, 4: {"raw48", "Start_Stop_Count"},
	5: {"raw16(raw16)", "Reallocated_Sector_Ct"}, 7: {"raw48", "Seek_Error_Rate"}, 9: {"raw24(raw8)", "Power_On_Hours"},
	10: {"raw48", "Spin_Retry_Count"}, 12: {"raw48", "Power_Cycle_Count"}, 187: {"raw48", "Reported_Uncorrect"},
	188: {"raw48", "Command_Timeout"}, 190: {"tempminmax", "Airflow_Temperature_Cel"}, 192: {"raw48", "Power-Off_Retract_Count"},
	193: {"raw48", "Load_Cycle_Count"}, 194: {"tempminmax", "Temperature_Celsius"}, 196: {"raw16(raw16)", "Reallocated_Event_Count"},
	197: {"raw48", "Current_Pending_Sector"}, 198: {"raw48", "Offline_Uncorrectable"}, 199: {"raw48", "UDMA_CRC_Error_Count"},
	200: {"raw48", "Multi_Zone_Error_Rate"}, 241: {"raw48", "Total_LBAs_Written"}, 242: {"raw48", "Total_LBAs_Read"},
}

// Load reads the first existing file of paths; without one, the DB only
// knows the Fallback attributes.
func Load(paths []string) *DB {
	for _, p := range paths {
		if data, err := os.ReadFile(p); err == nil {
			db := New(string(data))
			db.Path = p
			return db
		}
	}
	return New("")
}

var versionRe = regexp.MustCompile(`\$Id: drivedb\.h (\d+) (\S+)`)

// New builds a DB from drivedb.h source text.
func New(src string) *DB {
	db := &DB{defaults: map[int]AttrDef{}}
	for k, v := range Fallback {
		db.defaults[k] = v
	}
	for _, e := range Parse(src) {
		switch {
		case e.Family == "DEFAULT":
			applyPresets(db.defaults, e.Presets)
			continue
		case strings.HasPrefix(e.Family, "VERSION"):
			if m := versionRe.FindStringSubmatch(e.Family); m != nil {
				db.Version = "r" + m[1] + ", " + m[2]
			}
			continue
		case strings.HasPrefix(e.Family, "USB:"):
			continue
		}
		re, err := regexp.Compile("^(?:" + e.Model + ")$")
		if err != nil {
			continue // POSIX syntax Go's regexp does not support – skip the entry
		}
		e.modelRe = re
		if e.Firmware != "" {
			if e.firmwareRe, err = regexp.Compile("^(?:" + e.Firmware + ")$"); err != nil {
				continue
			}
		}
		db.entries = append(db.entries, e)
	}
	return db
}

// Models is the number of usable model entries.
func (db *DB) Models() int { return len(db.entries) }

// Lookup returns the attribute definitions, family and known-issue warning for
// a model. Like smartctl, the first entry whose model (and, if given,
// firmware) pattern matches wins.
func (db *DB) Lookup(model, firmware string) Match {
	m := Match{Defs: make(map[int]AttrDef, len(db.defaults))}
	for k, v := range db.defaults {
		m.Defs[k] = v
	}
	for _, e := range db.entries {
		if !e.modelRe.MatchString(model) || (e.firmwareRe != nil && !e.firmwareRe.MatchString(firmware)) {
			continue
		}
		applyPresets(m.Defs, e.Presets)
		m.Family, m.Warning = e.Family, strings.TrimSpace(e.Warning)
		return m
	}
	return m
}

var presetRe = regexp.MustCompile(`-v\s+(\d+),([^\s,]+)(?:,([^\s,]+))?`)

func applyPresets(defs map[int]AttrDef, presets string) {
	for _, m := range presetRe.FindAllStringSubmatch(presets, -1) {
		id, err := strconv.Atoi(m[1])
		if err != nil || id < 1 || id > 255 {
			continue
		}
		format := m[2]
		if i := strings.IndexByte(format, ':'); i >= 0 { // byte-order suffix, e.g. raw48:543210
			format = format[:i]
		}
		name := m[3]
		if name == "" || name == "HDD" || name == "SSD" { // drive-type suffix, not a name
			name = defs[id].Name
		}
		defs[id] = AttrDef{Format: format, Name: name}
	}
}

// Parse extracts { "a", "b", "c", "d", "e" } entries from drivedb.h,
// concatenating adjacent string literals and skipping comments.
func Parse(src string) []Entry {
	var out []Entry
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
					cur.WriteByte(unescape(src[i]))
					continue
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
				out = append(out, Entry{Family: fields[0], Model: fields[1], Firmware: fields[2], Warning: fields[3], Presets: fields[4]})
			}
			inEntry, haveStr = false, false
			cur.Reset()
		}
	}
	return out
}

func unescape(c byte) byte {
	switch c {
	case 'n':
		return '\n'
	case 't':
		return '\t'
	}
	return c // \" \\ and anything else: the character itself
}

// RawValue interprets the 6 raw bytes of an attribute (plus the reserved byte
// for 56-bit formats) according to a drivedb raw format. It returns the
// numeric value used for evaluation and a display string.
func RawValue(raw [7]byte, format string) (int64, string) {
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
	itoa := func(v int64) string { return strconv.FormatInt(v, 10) }

	switch base {
	case "raw8":
		return int64(raw[0]), itoa(int64(raw[0]))
	case "raw16", "raw24", "raw32":
		bits, _ := strconv.Atoi(base[3:])
		v := le(0, bits/8)
		s := itoa(v)
		if r48>>bits != 0 && extra != "" {
			s += " (" + restString(raw, bits/8, extra) + ")"
		}
		return v, s
	case "raw56":
		v := le(0, 7)
		return v, itoa(v)
	case "hex48":
		return r48, "0x" + strings.ToUpper(strconv.FormatInt(r48, 16))
	case "tempminmax":
		t := int64(raw[0])
		s := itoa(t)
		lo, hi := raw[2], raw[4]
		if lo != 0 || hi != 0 {
			if lo > hi { // some vendors store the maximum first
				lo, hi = hi, lo
			}
			s += " (Min/Max " + strconv.Itoa(int(lo)) + "/" + strconv.Itoa(int(hi)) + ")"
		}
		return t, s
	case "temp10x":
		v := le(0, 2) / 10
		return v, itoa(v)
	case "minutes", "min2hour":
		return r48 / 60, itoa(r48/60) + "h+" + itoa(r48%60) + "m"
	case "halfminutes", "halfmin2hour":
		return r48 / 120, itoa(r48/120) + "h+" + itoa((r48/2)%60) + "m"
	case "seconds", "sec2hour":
		return r48 / 3600, itoa(r48/3600) + "h+" + itoa((r48/60)%60) + "m"
	case "msec24hour32":
		h := le(0, 4)
		return h, itoa(h) + "h"
	}
	return r48, itoa(r48)
}

// restString formats the bytes above the primary value, e.g. for raw16(raw16)
// or raw24(raw8); avg16 shows the average of raw16(avg16).
func restString(raw [7]byte, from int, extra string) string {
	if strings.HasPrefix(extra, "avg") {
		return "avg " + strconv.Itoa(int(raw[from])|int(raw[from+1])<<8)
	}
	step := 2
	if strings.HasSuffix(extra, "8") {
		step = 1
	}
	var parts []string
	for i := from; i+step <= 6; i += step {
		v := int64(raw[i])
		if step == 2 {
			v |= int64(raw[i+1]) << 8
		}
		parts = append(parts, strconv.FormatInt(v, 10))
	}
	return strings.Join(parts, " ")
}
