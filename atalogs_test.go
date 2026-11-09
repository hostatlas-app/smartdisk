// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"encoding/binary"
	"strings"
	"testing"
)

// devstatPage builds a Device Statistics page with valid entries.
func devstatPage(page int, entries map[int]int64) []byte {
	b := make([]byte, 512)
	binary.LittleEndian.PutUint16(b, 1) // revision
	b[2] = byte(page)
	for i, v := range entries {
		binary.LittleEndian.PutUint64(b[i*8:], uint64(v)&0x00FFFFFFFFFFFFFF)
		b[i*8+7] = 0xC0 // supported + valid
	}
	return b
}

// farmChunk encodes four serial characters the way FARM stores them.
func farmChunk(s string) uint64 {
	var w uint64
	for _, c := range []byte(s) {
		w = w<<8 | uint64(c)
	}
	return farmSwap(w)
}

func farmPages(poh, cycles int64, serial string) (h, info []byte) {
	put := func(b []byte, i int, v uint64) { binary.LittleEndian.PutUint64(b[i*8:], 0xC0<<56|v) }
	h, info = make([]byte, 512), make([]byte, 512)
	put(h, 0, farmSignature)
	put(info, 0, 1)
	put(info, 2, farmChunk(serial[:4]))
	put(info, 3, farmChunk(serial[4:]))
	put(info, 19, uint64(poh))
	put(info, 23, uint64(cycles))
	put(info, 42, 2) // CMR
	put(info, 45, uint64('2')|uint64('3')<<8|uint64('4')<<16|uint64('8')<<24)
	return
}

func TestParseDevStats(t *testing.T) {
	d := parseDevStats(map[int][]byte{
		1: devstatPage(1, map[int]int64{1: 919, 2: 4504, 3: 1000, 5: 2000}),
		5: devstatPage(5, map[int]int64{1: 36, 4: 54, 5: 18, 11: 60}),
		7: devstatPage(7, map[int]int64{1: 12}),
	})
	if d == nil || *d.PowerOnHours != 4504 || *d.PowerOnResets != 919 || *d.HighestTemp != 54 ||
		*d.LowestTemp != 18 || *d.MaxOperatingTemp != 60 || *d.EnduranceUsedPercent != 12 {
		t.Fatalf("%+v", d)
	}
	if d.ReportedUncorrectable != nil {
		t.Error("absent page must stay nil")
	}
	// A wrong page number in the header invalidates the page.
	if parseDevStats(map[int][]byte{1: devstatPage(3, map[int]int64{2: 1})}) != nil {
		t.Error("mismatched page header should be ignored")
	}
}

func TestParseFarm(t *testing.T) {
	h, info := farmPages(31234, 75, "ZL2ABCDE")
	f := parseFarm(h, info)
	if f == nil || f.PowerOnHours != 31234 || f.PowerCycles != 75 || f.Serial != "ZL2ABCDE" ||
		f.Recording != "CMR" || f.Assembled != "2023, week 48" {
		t.Fatalf("%+v", f)
	}
	h[0] = 0 // broken signature
	if parseFarm(h, info) != nil {
		t.Error("invalid signature must be rejected")
	}
}

// The classic resold-Seagate case: SMART says 12 h, FARM says 31,234 h.
func TestResetSMARTIsDetected(t *testing.T) {
	raw := &usbSMARTRaw{
		identify: fakeIdentify(),
		data:     fakeSmart([][]byte{attr(9, false, 100, 100, 12), attr(12, false, 100, 100, 3)}),
		thresh:   fakeSmart([][]byte{{9, 0}, {12, 0}}),
		logs:     map[string][]byte{},
	}
	raw.logs["seagate_farm_page_0"], raw.logs["seagate_farm_page_1"] = farmPages(31234, 75, "5QG65M7F")
	raw.logs["ata_devstat_page_1"] = devstatPage(1, map[int]int64{1: 75, 2: 31230})
	s := raw.toSmartData(loadDriveDB())
	h := evaluate(s)
	if h.Level != LevelCaution {
		t.Fatalf("level %s", h.Level.label())
	}
	joined := strings.Join(h.Reasons, " | ")
	for _, want := range []string{"FARM log shows 31,234 h", "device statistics shows 31,230 h", "75"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if realHours(s) != 31234 {
		t.Errorf("real hours %d", realHours(s))
	}

	// Consistent values: no warning.
	raw.logs["seagate_farm_page_0"], raw.logs["seagate_farm_page_1"] = farmPages(12, 3, "5QG65M7F")
	raw.logs["ata_devstat_page_1"] = devstatPage(1, map[int]int64{1: 3, 2: 12})
	if h := evaluate(raw.toSmartData(loadDriveDB())); h.Level != LevelGood {
		t.Errorf("consistent drive should be GOOD: %v", h.Reasons)
	}
}

func TestUsageAndRecording(t *testing.T) {
	if got := usageProfile(4504, 919); !strings.Contains(got, "4.9 h") || !strings.Contains(got, "desktop") {
		t.Error(got)
	}
	if got := usageProfile(30000, 50); !strings.Contains(got, "server") {
		t.Error(got)
	}
	if recording(&SmartData{ModelFamily: "Seagate BarraCuda 3.5 (SMR)"}) != "SMR" ||
		recording(&SmartData{ModelFamily: "Western Digital Red (CMR)"}) != "CMR" ||
		recording(&SmartData{ModelFamily: "Western Digital Ultrastar"}) != "" {
		t.Error("recording type from family")
	}
	if looksLikeDriveSerial("012345678966") || !looksLikeDriveSerial("5QG65M7F") {
		t.Error("bridge placeholder serial detection")
	}
}
