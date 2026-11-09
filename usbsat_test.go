// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"encoding/binary"
	"testing"
)

func putATAString(b []byte, word int, s string, words int) {
	buf := make([]byte, words*2)
	for i := range buf {
		buf[i] = ' '
	}
	copy(buf, s)
	for w := 0; w < words; w++ {
		b[(word+w)*2] = buf[w*2+1]
		b[(word+w)*2+1] = buf[w*2]
	}
}

func fixChecksum(b []byte) {
	var sum byte
	for _, c := range b[:511] {
		sum += c
	}
	b[511] = -sum
}

func fakeIdentify() []byte {
	b := make([]byte, 512)
	putATAString(b, 10, "5QG65M7F", 10)
	putATAString(b, 23, "81.00A81", 4)
	putATAString(b, 27, "WDC WD120EDAZ-11F3RA0", 20)
	w := func(n int, v uint16) { binary.LittleEndian.PutUint16(b[n*2:], v) }
	w(82, 1)     // SMART supported
	w(85, 1)     // SMART enabled
	w(83, 1<<10) // 48-bit LBA
	sectors := uint64(23437770752)
	w(100, uint16(sectors))
	w(101, uint16(sectors>>16))
	w(102, uint16(sectors>>32))
	w(217, 5400)
	w(76, 0b1110) // 1.5/3/6 Gb/s
	w(77, 3<<1)   // current 6 Gb/s
	w(168, 2)     // 3.5"
	b[510] = 0xA5
	fixChecksum(b)
	return b
}

func fakeSmart(entries [][]byte) []byte {
	b := make([]byte, 512)
	for i, e := range entries {
		copy(b[2+i*12:], e)
	}
	fixChecksum(b)
	return b
}

// attr builds one 12-byte attribute entry.
func attr(id byte, prefail bool, value, worst byte, raw ...byte) []byte {
	e := make([]byte, 12)
	e[0] = id
	if prefail {
		e[1] = 1
	}
	e[3], e[4] = value, worst
	copy(e[5:], raw)
	return e
}

func TestIdentifyDecode(t *testing.T) {
	id := parseIdentify(fakeIdentify())
	if id.Model != "WDC WD120EDAZ-11F3RA0" || id.Serial != "5QG65M7F" || id.Firmware != "81.00A81" {
		t.Fatalf("strings: %+v", id)
	}
	if id.Sectors*uint64(id.LogicalSize) != 12000138625024 {
		t.Errorf("capacity %d", id.Sectors*uint64(id.LogicalSize))
	}
	if id.Rotation == nil || *id.Rotation != 5400 || id.SataMax != "6.0 Gb/s" || id.SataCur != "6.0 Gb/s" || id.FormFactor != `3.5"` {
		t.Errorf("details: %+v", id)
	}
	if !id.SmartSupported || !id.SmartEnabled {
		t.Error("SMART flags")
	}
}

func TestUSBSmartDecode(t *testing.T) {
	raw := &usbSMARTRaw{
		identify: fakeIdentify(),
		data: fakeSmart([][]byte{
			attr(5, true, 100, 100, 0, 0),
			attr(9, false, 98, 98, 0x3A, 0x47), // 18234 h
			attr(12, false, 100, 100, 0x38, 0x01),
			attr(194, false, 150, 120, 38, 0, 20, 0, 45, 0),
			attr(197, false, 100, 100, 2),
		}),
		thresh: fakeSmart([][]byte{{5, 5}, {9, 0}, {12, 0}, {194, 0}, {197, 0}}),
	}
	s := raw.toSmartData(loadDriveDB())
	if s.PowerOnTime == nil || s.PowerOnTime.Hours != 18234 {
		t.Errorf("power on: %+v", s.PowerOnTime)
	}
	if s.PowerCycleCount == nil || *s.PowerCycleCount != 312 {
		t.Errorf("cycles: %v", s.PowerCycleCount)
	}
	if s.Temperature == nil || s.Temperature.Current != 38 {
		t.Errorf("temp: %+v", s.Temperature)
	}
	if s.SmartStatus == nil || !s.SmartStatus.Passed {
		t.Error("status should be passed")
	}
	h := evaluate(s)
	if h.Level != LevelCaution {
		t.Errorf("2 pending sectors should give CAUTION, got %s %v", h.Level.label(), h.Reasons)
	}

	// Value at/below threshold on a pre-fail attribute → failing.
	raw.data = fakeSmart([][]byte{attr(5, true, 5, 5, 0xFF, 0x0F)})
	s = raw.toSmartData(loadDriveDB())
	if s.SmartStatus.Passed || evaluate(s).Level != LevelBad {
		t.Error("threshold crossing should be BAD")
	}
}

func TestFindBOTInterface(t *testing.T) {
	cfg := []byte{
		9, 2, 32, 0, 1, 1, 0, 0x80, 50, // configuration
		9, 4, 0, 0, 2, 8, 6, 0x50, 0, // interface 0, BOT
		7, 5, 0x81, 2, 0, 2, 0, // bulk in
		7, 5, 0x02, 2, 0, 2, 0, // bulk out
	}
	iface, in, out, _, err := findBOTInterface(cfg)
	if err != nil || iface != 0 || in != 0x81 || out != 0x02 {
		t.Fatalf("got %d %x %x %v", iface, in, out, err)
	}
	uas := []byte{9, 2, 18, 0, 1, 1, 0, 0x80, 50, 9, 4, 0, 0, 4, 8, 6, 0x62, 0}
	if _, _, _, uasOnly, err := findBOTInterface(uas); err == nil || !uasOnly {
		t.Error("UAS-only device should be reported")
	}
}
