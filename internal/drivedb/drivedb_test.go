// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package drivedb

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testDB(t *testing.T) *DB {
	t.Helper()
	db := Load([]string{filepath.Join(t.TempDir(), "missing.h"), "testdata/drivedb.h"})
	if db.Path != "testdata/drivedb.h" {
		t.Fatalf("loaded %q", db.Path)
	}
	return db
}

func TestParseFixture(t *testing.T) {
	src, _ := os.ReadFile("testdata/drivedb.h")
	entries := Parse(string(src))
	if len(entries) != 10 {
		t.Fatalf("got %d entries", len(entries))
	}
	def := entries[1]
	if def.Family != "DEFAULT" || !strings.Contains(def.Presets, "-v 9,raw24(raw8),Power_On_Hours -v 10,") {
		t.Errorf("adjacent literals must be concatenated: %q", def.Presets)
	}
	wd := entries[2]
	if wd.Family != "Western Digital Ultrastar (He10/12)" || wd.Model != "WDC WD(80|100|120)E(DA|DB)Z-.*" {
		t.Errorf("comment with quotes/braces must be skipped: %+v", wd)
	}
	if w := entries[4].Warning; w != "This firmware may hang after 5184 hours.\nUpdate to 0011." {
		t.Errorf("escape sequences: %q", w)
	}
}

func TestLoadAndVersion(t *testing.T) {
	db := testDB(t)
	if db.Version != "r5706, 2025-04-27" {
		t.Errorf("version %q", db.Version)
	}
	// DEFAULT, VERSION and USB entries are not models; the POSIX regex entry is skipped.
	if db.Models() != 4 {
		t.Errorf("models = %d", db.Models())
	}
	empty := Load([]string{filepath.Join(t.TempDir(), "nope")})
	if empty.Path != "" || empty.Models() != 0 || empty.Lookup("x", "").Defs[9].Name != "Power_On_Hours" {
		t.Error("without drivedb.h the fallback table must be used")
	}
}

func TestLookup(t *testing.T) {
	db := testDB(t)

	m := db.Lookup("WDC WD120EDBZ-11B1HA0", "85.00A85")
	if m.Family != "Western Digital Ultrastar (He10/12)" || m.Defs[9].Format != "raw24(raw8)" || m.Warning != "" {
		t.Errorf("WD: %+v", m)
	}
	// "-v 10,raw48,Spin_Retry_Count,HDD": the drive-type suffix is not a name.
	if m.Defs[10].Name != "Spin_Retry_Count" {
		t.Errorf("drive-type suffix: %+v", m.Defs[10])
	}

	sg := db.Lookup("ST4000DM004-2CV104", "0001")
	if sg.Family != "Seagate BarraCuda 3.5 (SMR)" || sg.Defs[9] != (AttrDef{"msec24hour32", "Power_On_Hours"}) {
		t.Errorf("Seagate presets: %+v", sg.Defs[9])
	}
	if sg.Defs[240].Name != "Head_Flying_Hours" || sg.Defs[188].Format != "raw16" {
		t.Errorf("model-specific attributes: %+v %+v", sg.Defs[240], sg.Defs[188])
	}

	// Firmware-specific entry with a warning; other firmware falls through.
	if b := db.Lookup("BUGGY SSD 1TB", "0010"); !strings.HasPrefix(b.Warning, "This firmware may hang") || b.Defs[9].Format != "raw48" {
		t.Errorf("buggy firmware: %+v", b)
	}
	if b := db.Lookup("BUGGY SSD 1TB", "0011"); b.Family != "Buggy SSD (fixed firmware)" || b.Warning != "" {
		t.Errorf("fixed firmware: %+v", b)
	}

	if u := db.Lookup("UNKNOWN DRIVE", ""); u.Family != "" || u.Defs[194].Format != "tempminmax" {
		t.Errorf("unknown model: %+v", u)
	}
	// Lookups must not modify the shared defaults.
	if db.Lookup("WDC WD120EDBZ-1", "").Defs[9].Format != "raw24(raw8)" {
		t.Error("defaults were modified by an earlier lookup")
	}
}

func TestRawValue(t *testing.T) {
	r := func(b ...byte) (a [7]byte) { copy(a[:], b); return }
	for _, c := range []struct {
		raw    [7]byte
		format string
		val    int64
		str    string
	}{
		{r(0x99, 0x11), "raw48", 4505, "4505"},
		{r(0x99, 0x11, 0, 0x08), "raw24(raw8)", 4505, "4505 (8 0 0)"},
		{r(0x9c, 0x01, 0x9d, 0x01, 8), "raw16(avg16)", 412, "412 (avg 413)"},
		{r(0x10, 0, 0x05), "raw16(raw16)", 16, "16 (5 0)"},
		{r(0x10), "raw16(raw16)", 16, "16"},
		{r(0xff, 0x01), "raw8", 255, "255"},
		{r(1, 2, 3, 4, 5, 6, 7), "raw56", 0x07060504030201, "1976943448883713"},
		{r(0xab, 0xcd), "hex48", 0xcdab, "0xCDAB"},
		{r(37, 0, 18, 0, 54), "tempminmax", 37, "37 (Min/Max 18/54)"},
		{r(37, 0, 54, 0, 18), "tempminmax", 37, "37 (Min/Max 18/54)"},
		{r(37), "tempminmax", 37, "37"},
		{r(0x6e, 0x01), "temp10x", 36, "36"},
		{r(0x3c, 0x00, 0x00), "minutes", 1, "1h+0m"},
		{r(0x78), "halfminutes", 1, "1h+0m"},
		{r(0x10, 0x0e), "seconds", 1, "1h+0m"},
		{r(0x02, 0x7a, 0, 0, 0x10, 0x27), "msec24hour32", 0x7a02, "31234h"},
		{r(5), "unknownformat", 5, "5"},
	} {
		v, s := RawValue(c.raw, c.format)
		if v != c.val || s != c.str {
			t.Errorf("%s % x: got %d %q, want %d %q", c.format, c.raw, v, s, c.val, c.str)
		}
	}
}

func FuzzParse(f *testing.F) {
	src, _ := os.ReadFile("testdata/drivedb.h")
	f.Add(string(src))
	f.Add(`{ "a", "b", "c", "d", "e" } /* unterminated`)
	f.Fuzz(func(t *testing.T, s string) {
		for _, e := range Parse(s) {
			_ = e.Family
		}
		New(s).Lookup("WDC WD120EDBZ", "1") // must never panic
	})
}

func FuzzRawValue(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7}, "raw24(raw8)")
	f.Fuzz(func(t *testing.T, b []byte, format string) {
		var raw [7]byte
		copy(raw[:], b)
		RawValue(raw, format)
	})
}

func TestLookupUSB(t *testing.T) {
	db := testDB(t)
	for _, c := range []struct {
		vid, pid uint16
		name     string
		nvme     bool
		ok       bool
	}{
		{0x0bda, 0x9210, "Realtek RTL9210", true, true},
		{0x04e8, 0x61fb, "Samsung Portable SSD T7, ASMedia ASM2362", true, true},
		{0x1058, 0x25a3, "Western Digital", false, true}, // WD Elements: SAT
		{0x152d, 0x0567, "", false, false},               // JMicron JMS567 is a SATA bridge, unknown here
		{0x1234, 0x5678, "", false, false},
	} {
		b, ok := db.LookupUSB(c.vid, c.pid)
		if ok != c.ok || b.Name != c.name || b.NVMe() != c.nvme {
			t.Errorf("%04x:%04x → %+v %v", c.vid, c.pid, b, ok)
		}
	}
	// Without drivedb.h the fallback list still recognizes NVMe bridges.
	empty := New("")
	if b, ok := empty.LookupUSB(0x0bda, 0x9210); !ok || !b.NVMe() || !b.Realtek() || b.Name != "Realtek RTL9210" {
		t.Errorf("fallback: %+v %v", b, ok)
	}
	if b, _ := empty.LookupUSB(0x0bda, 0x9211); !b.NVMe() || b.Realtek() {
		t.Errorf("RTL9211 may be NVMe or SATA: %+v", b)
	}
	if b, _ := db.LookupUSB(0x0bda, 0x9210); !b.Realtek() {
		t.Errorf("drivedb.h: %+v", b)
	}
	if _, ok := empty.LookupUSB(0x152d, 0x0567); ok {
		t.Error("JMS567 (SATA) must not be in the NVMe fallback list")
	}
}
