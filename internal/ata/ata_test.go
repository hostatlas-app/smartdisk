// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package ata

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// ---- helpers building synthetic sectors -------------------------------------------

func putString(b []byte, word int, s string, words int) {
	buf := []byte(strings.Repeat(" ", words*2))
	copy(buf, s)
	for w := 0; w < words; w++ {
		b[(word+w)*2], b[(word+w)*2+1] = buf[w*2+1], buf[w*2]
	}
}

func fixChecksum(b []byte) { b[511] = -sum(b[:511]) }

func sum(b []byte) (s byte) {
	for _, c := range b {
		s += c
	}
	return
}

func identify(model, serial string, rpm uint16) []byte {
	b := make([]byte, 512)
	putString(b, 10, serial, 10)
	putString(b, 23, "81.00A81", 4)
	putString(b, 27, model, 20)
	w := func(n int, v uint16) { binary.LittleEndian.PutUint16(b[n*2:], v) }
	w(82, 1)
	w(85, 1)
	w(83, 1<<10)
	sectors := uint64(23437770752)
	w(100, uint16(sectors))
	w(101, uint16(sectors>>16))
	w(102, uint16(sectors>>32))
	w(217, rpm)
	w(76, 0b1110)
	w(77, 3<<1)
	w(168, 2)
	b[510] = 0xA5
	fixChecksum(b)
	return b
}

// sector writes 12-byte entries starting at offset 2 and fixes the checksum.
func sector(entries ...[]byte) []byte {
	b := make([]byte, 512)
	for i, e := range entries {
		copy(b[2+i*12:], e)
	}
	fixChecksum(b)
	return b
}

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

func emptyDB() *drivedb.DB { return drivedb.New("") }

// ---- IDENTIFY ----------------------------------------------------------------------

func TestParseIdentify(t *testing.T) {
	id, err := ParseIdentify(identify("WDC WD120EDAZ-11F3RA0", "5QG65M7F", 5400))
	if err != nil {
		t.Fatal(err)
	}
	if id.Model != "WDC WD120EDAZ-11F3RA0" || id.Serial != "5QG65M7F" || id.Firmware != "81.00A81" {
		t.Errorf("strings: %+v", id)
	}
	if id.Sectors*uint64(id.LogicalSize) != 12000138625024 || id.LogicalSize != 512 {
		t.Errorf("capacity: %d × %d", id.Sectors, id.LogicalSize)
	}
	if id.Rotation == nil || *id.Rotation != 5400 || id.SataMax != "6.0 Gb/s" || id.SataCur != "6.0 Gb/s" ||
		id.FormFactor != `3.5"` || !id.SmartSupported || !id.SmartEnabled {
		t.Errorf("details: %+v", id)
	}
}

// featureList writes features as "Name" or "Name=on|off".
func featureList(fs []smart.Feature) string {
	var out []string
	for _, f := range fs {
		switch {
		case f.Enabled == nil:
			out = append(out, f.Name)
		case *f.Enabled:
			out = append(out, f.Name+"=on")
		default:
			out = append(out, f.Name+"=off")
		}
	}
	return strings.Join(out, " ")
}

func TestIdentifyFeatures(t *testing.T) {
	b := identify("SSD", "S1", 1)
	w := func(n int, v uint16) { binary.LittleEndian.PutUint16(b[n*2:], v) }
	w(80, 1<<12|1<<11|1<<10|1<<6) // claims up to ACS-5
	w(222, 0x1000|1<<10|1<<8)     // serial, SATA 3.5
	w(82, 1|1<<5|1<<6)
	w(83, 0x4000|1<<10|1<<9|1<<3)
	w(85, 1|1<<5)      // SMART and write cache on, look-ahead off
	w(86, 1<<9)        // AAM on, APM off
	w(87, 0x4000)      // words 85–87 valid
	w(76, 0b1110|1<<8) // NCQ
	w(78, 1<<8)        // DevSleep supported …
	w(79, 1<<8)        // … and on
	w(169, 1)          // TRIM
	fixChecksum(b)
	id, err := ParseIdentify(b)
	if err != nil || id.Standard != "ACS-5" || id.SataVersion != "SATA 3.5" {
		t.Fatalf("standards: %q %q %v", id.Standard, id.SataVersion, err)
	}
	want := "S.M.A.R.T.=on 48-bit LBA APM=off AAM=on NCQ TRIM DevSleep=on Write cache=on Read look-ahead=off"
	if got := featureList(id.Features); got != want {
		t.Errorf("features:\n got %s\nwant %s", got, want)
	}

	// Words 85–87 without their signature: supported, state unknown.
	w(87, 0)
	w(169, 0xFFFF) // TRIM word not implemented
	w(80, 0xFFFF)  // no standard reported
	w(222, 0)      // no transport version: just "SATA"
	fixChecksum(b)
	id, _ = ParseIdentify(b)
	if got := featureList(id.Features); got != "S.M.A.R.T. 48-bit LBA APM AAM NCQ DevSleep=on Write cache Read look-ahead" {
		t.Errorf("unknown states: %s", got)
	}
	if id.Standard != "" || id.SataVersion != "SATA" {
		t.Errorf("unreported standards: %q %q", id.Standard, id.SataVersion)
	}

	// Words 82–83 invalid and no SATA capabilities: nothing is claimed.
	w(83, 0)
	w(76, 0xFFFF)
	w(80, 1<<2) // only ATA-2: not named
	fixChecksum(b)
	if id, _ = ParseIdentify(b); len(id.Features) != 0 || id.Standard != "" {
		t.Errorf("invalid words: %+v %q", id.Features, id.Standard)
	}
}

func TestSataVersion(t *testing.T) {
	for w, want := range map[uint16]string{
		0: "SATA", 0xFFFF: "SATA", 0x0020: "SATA", // parallel transport
		0x1000: "SATA", 0x1001: "ATA8-AST", 0x1020: "SATA 3.0", 0x1100: "SATA 3.3",
	} {
		if got := sataVersion(w); got != want {
			t.Errorf("sataVersion(%#04x) = %q, want %q", w, got, want)
		}
	}
}

func TestParseIdentifyVariants(t *testing.T) {
	b := identify("SSD", "S1", 1) // rotation 1 = non-rotating
	if id, _ := ParseIdentify(b); id.Rotation == nil || *id.Rotation != 0 {
		t.Error("rotation 1 must mean SSD")
	}

	b = identify("OLD", "S1", 0)
	binary.LittleEndian.PutUint16(b[83*2:], 0) // no 48-bit LBA
	binary.LittleEndian.PutUint16(b[60*2:], 0x5678)
	binary.LittleEndian.PutUint16(b[61*2:], 0x0012)
	binary.LittleEndian.PutUint16(b[106*2:], 0x4000|1<<12) // 4Kn logical sectors
	binary.LittleEndian.PutUint16(b[117*2:], 2048)         // in words
	binary.LittleEndian.PutUint16(b[76*2:], 0xFFFF)        // no SATA capabilities
	fixChecksum(b)
	id, err := ParseIdentify(b)
	if err != nil || id.Sectors != 0x125678 || id.LogicalSize != 4096 || id.Rotation != nil || id.SataMax != "" {
		t.Errorf("28-bit/4Kn: %+v %v", id, err)
	}

	b = identify("X", "S", 0)
	b[100]++ // break the checksum
	if _, err := ParseIdentify(b); err == nil {
		t.Error("bad checksum accepted")
	}
	b[510] = 0 // no checksum signature: not verified
	if _, err := ParseIdentify(b); err != nil {
		t.Error("identify without checksum signature rejected")
	}
	if _, err := ParseIdentify(make([]byte, 100)); err == nil {
		t.Error("short sector accepted")
	}

	b = identify("X", "S", 0)
	b[27*2+1] = 0 // a NUL inside the model string
	fixChecksum(b)
	if id, _ := ParseIdentify(b); strings.ContainsRune(id.Model, 0) {
		t.Error("non-printable bytes must be dropped")
	}
}

// ---- SMART data --------------------------------------------------------------------

func TestDecodeSynthetic(t *testing.T) {
	d, err := Decode(Sectors{
		Identify: identify("WDC WD120EDAZ-11F3RA0", "5QG65M7F", 5400),
		SmartData: sector(
			attr(5, true, 100, 100, 3),
			attr(9, false, 98, 98, 0x3A, 0x47),
			attr(12, false, 100, 100, 0x38, 0x01),
			attr(190, false, 60, 50, 40),
			attr(194, false, 150, 120, 38, 0, 20, 0, 45),
			attr(200, false, 100, 50, 1),
			attr(250, false, 100, 100, 7),
		),
		Thresholds: sector([]byte{5, 5}, []byte{9, 0}, []byte{200, 60}, []byte{250, 0xFE}),
	}, emptyDB())
	if err != nil {
		t.Fatal(err)
	}
	if d.PowerOnTime == nil || d.PowerOnTime.Hours != 18234 || *d.PowerCycleCount != 312 {
		t.Errorf("hours/cycles: %+v %v", d.PowerOnTime, d.PowerCycleCount)
	}
	if d.Temperature == nil || d.Temperature.Current != 38 {
		t.Errorf("194 must win over 190: %+v", d.Temperature)
	}
	if d.SmartStatus == nil || !d.SmartStatus.Passed {
		t.Error("status should be passed")
	}
	if a := d.Attr(200); a.WhenFailed != "past" {
		t.Errorf("worst below threshold = past, got %q", a.WhenFailed)
	}
	if a := d.Attr(250); a.WhenFailed != "" || a.Name != "Unknown_Attribute" {
		t.Errorf("threshold 0xFE is not evaluated: %+v", a)
	}
	if d.Attr(194).Raw.String != "38 (Min/Max 20/45)" {
		t.Errorf("raw string: %q", d.Attr(194).Raw.String)
	}
	if d.UserCapacity.Bytes != 12000138625024 || d.Device.Protocol != "ATA" || d.SataVersion.String != "SATA" {
		t.Error("identity fields")
	}
	if len(d.Raw[RawIdentify]) != 512 || len(d.Raw[RawSmartData]) != 512 || d.Raw[RawSelfTestLog] != nil {
		t.Error("raw sectors must be kept unmodified, absent ones omitted")
	}
}

func TestDecodeFailingAndWithoutThresholds(t *testing.T) {
	id := identify("X", "S", 7200)
	d, _ := Decode(Sectors{Identify: id, SmartData: sector(attr(5, true, 5, 5, 0xFF, 0x0F)), Thresholds: sector([]byte{5, 5})}, emptyDB())
	if d.SmartStatus.Passed || d.Attr(5).WhenFailed != "now" {
		t.Error("pre-fail attribute at its threshold must fail the drive")
	}
	d, _ = Decode(Sectors{Identify: id, SmartData: sector(attr(10, false, 5, 5, 1)), Thresholds: sector([]byte{10, 5})}, emptyDB())
	if !d.SmartStatus.Passed || d.Attr(10).WhenFailed != "now" {
		t.Error("an old-age attribute below threshold is flagged but does not fail the drive")
	}
	d, _ = Decode(Sectors{Identify: id, SmartData: sector(attr(5, true, 5, 5))}, emptyDB())
	if d.SmartStatus != nil {
		t.Error("without thresholds the overall status is unknown")
	}
	d, _ = Decode(Sectors{Identify: id, SmartData: sector(attr(5, true, 5, 5)), Thresholds: make([]byte, 512)}, emptyDB())
	if d.SmartStatus == nil {
		t.Error("an all-zero thresholds sector has a valid checksum")
	}
	bad := sector([]byte{5, 5})
	bad[3]++
	if d, _ := Decode(Sectors{Identify: id, SmartData: sector(attr(5, true, 5, 5)), Thresholds: bad}, emptyDB()); d.SmartStatus != nil {
		t.Error("thresholds with a bad checksum must be ignored")
	}
	if d, _ := Decode(Sectors{Identify: id}, emptyDB()); d.HasSMART() || d.ModelName != "X" {
		t.Error("identify only: identity without SMART")
	}
	if _, err := Decode(Sectors{}, emptyDB()); err == nil {
		t.Error("missing identify must fail")
	}
}

func TestSelfTestLogAndErrorLog(t *testing.T) {
	log := make([]byte, 512)
	put := func(i int, typ, status byte, hours uint16) {
		e := log[2+i*24:]
		e[0], e[1] = typ, status<<4
		binary.LittleEndian.PutUint16(e[2:], hours)
	}
	put(0, 0x01, 0, 100) // oldest
	put(1, 0x02, 7, 200) // read failure
	put(2, 0x01, 1, 300) // aborted (newest)
	put(3, 0x55, 9, 50)  // stale entry beyond the newest, unknown type and status
	log[508] = 3
	fixChecksum(log)
	errs := make([]byte, 512)
	binary.LittleEndian.PutUint16(errs[452:], 4)
	fixChecksum(errs)

	d, _ := Decode(Sectors{Identify: identify("X", "S", 0), SelfTestLog: log, ErrorLog: errs}, emptyDB())
	tests := d.SelfTests()
	if len(tests) != 4 || tests[0].LifetimeHours != 300 || tests[1].LifetimeHours != 200 || tests[2].LifetimeHours != 100 {
		t.Fatalf("order: %+v", tests)
	}
	if tests[0].Status.Passed != nil || *tests[1].Status.Passed || !*tests[2].Status.Passed {
		t.Error("passed flags: aborted = nil, read failure = false, completed = true")
	}
	if tests[1].Status.String != "Completed: read failure" || tests[1].Type.String != "Extended offline" {
		t.Errorf("texts: %+v", tests[1])
	}
	if tests[3].Type.String != "type 0x55" || tests[3].Status.String != "Unknown status 9" {
		t.Errorf("unknown type/status: %+v", tests[3])
	}
	if d.ErrorLogCount() != 4 {
		t.Errorf("error count %d", d.ErrorLogCount())
	}

	log[508] = 99 // invalid newest index
	fixChecksum(log)
	if d, _ := Decode(Sectors{Identify: identify("X", "S", 0), SelfTestLog: log}, emptyDB()); len(d.SelfTests()) != 0 {
		t.Error("an invalid newest index must yield an empty log")
	}
}

func TestSelfTestState(t *testing.T) {
	data := sector()
	data[363] = 0xF3
	data[372], data[373] = 2, 0xFF
	binary.LittleEndian.PutUint16(data[375:], 1234)
	st := SelfTestState(data)
	if st.SelfTest.Status.String != "Self-test in progress" || *st.SelfTest.Status.RemainingPercent != 30 ||
		st.SelfTest.PollingMinutes.Short != 2 || st.SelfTest.PollingMinutes.Extended != 1234 {
		t.Errorf("%+v", st)
	}
	data[363], data[373] = 0x00, 90
	if st := SelfTestState(data); st.SelfTest.Status.RemainingPercent != nil || st.SelfTest.PollingMinutes.Extended != 90 {
		t.Errorf("idle: %+v", st)
	}
	if SelfTestState(make([]byte, 10)) != nil {
		t.Error("short sector")
	}
}

// ---- real drive --------------------------------------------------------------------

func loadFixture(t *testing.T, name string) Sectors {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ Raw map[string]string }
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	raw := map[string][]byte{}
	for k, v := range f.Raw {
		if raw[k], err = base64.StdEncoding.DecodeString(v); err != nil {
			t.Fatal(err)
		}
	}
	s := Sectors{Identify: raw[RawIdentify], SmartData: raw[RawSmartData], Thresholds: raw[RawThresholds],
		SelfTestLog: raw[RawSelfTestLog], ErrorLog: raw[RawErrorLog], Logs: map[string][]byte{}}
	for k, v := range raw {
		if strings.HasPrefix(k, "ata_devstat_") {
			s.Logs[k] = v
		}
	}
	return s
}

// Sectors read from a real WD Elements 12 TB (serial replaced).
func TestDecodeRealWDElements(t *testing.T) {
	d, err := Decode(loadFixture(t, "wd-elements-12tb.json"), emptyDB())
	if err != nil {
		t.Fatal(err)
	}
	if d.ModelName != "WDC WD120EDBZ-11B1HA0" || d.SerialNumber != "TESTSERIAL01" || d.FirmwareVersion != "85.00A85" {
		t.Errorf("identity: %q %q %q", d.ModelName, d.SerialNumber, d.FirmwareVersion)
	}
	if d.UserCapacity.Bytes != 12000138625024 || *d.RotationRate != 7200 || d.FormFactor.Name != `3.5"` {
		t.Errorf("capacity/rotation: %d %v %q", d.UserCapacity.Bytes, *d.RotationRate, d.FormFactor.Name)
	}
	if d.PowerOnTime.Hours != 4505 || *d.PowerCycleCount != 919 || d.Temperature.Current != 37 {
		t.Errorf("hours/cycles/temp: %d %d %d", d.PowerOnTime.Hours, *d.PowerCycleCount, d.Temperature.Current)
	}
	if d.AtaVersion.String != "ACS-2" || d.SataVersion.String != "SATA 3.2" {
		t.Errorf("standards: %q %q", d.AtaVersion.String, d.SataVersion.String)
	}
	if got := featureList(d.Features); got != "S.M.A.R.T.=on 48-bit LBA APM=off NCQ Write cache=on Read look-ahead=on" {
		t.Errorf("features: %s", got)
	}
	if !d.SmartStatus.Passed || len(d.AtaSmartAttributes.Table) != 18 {
		t.Errorf("status/attributes: %v %d", d.SmartStatus, len(d.AtaSmartAttributes.Table))
	}
	for _, id := range []int{5, 197, 198} {
		if d.Attr(id).Raw.Value != 0 {
			t.Errorf("attribute %d raw %d", id, d.Attr(id).Raw.Value)
		}
	}
	if ts := d.SelfTests(); len(ts) == 0 || ts[0].Status.String != "Completed without error" || ts[0].LifetimeHours != 4505 {
		t.Errorf("self-test log: %+v", ts)
	}
	ds := d.DevStats
	if ds == nil || *ds.PowerOnHours != 4505 || *ds.HighestTemp != 54 || *ds.LowestTemp != 18 || *ds.MaxOperatingTemp != 65 {
		t.Fatalf("device statistics: %+v", ds)
	}
	if d.BytesWritten() < 13e12 || d.BytesWritten() > 13.2e12 {
		t.Errorf("bytes written %d", d.BytesWritten())
	}
	if run, ok := d.SelfTestRunning(); ok {
		t.Errorf("no test should be running (%d)", run)
	}
}

// ---- logs --------------------------------------------------------------------------

func devstatPage(page int, entries map[int]int64) []byte {
	b := make([]byte, 512)
	binary.LittleEndian.PutUint16(b, 1)
	b[2] = byte(page)
	for i, v := range entries {
		binary.LittleEndian.PutUint64(b[i*8:], uint64(v)&0x00FFFFFFFFFFFFFF)
		b[i*8+7] = 0xC0
	}
	return b
}

func farmPages(poh, cycles int64, serial string) (h, info []byte) {
	chunk := func(s string) uint64 {
		var w uint64
		for _, c := range []byte(s) {
			w = w<<8 | uint64(c)
		}
		return FarmSwap(w)
	}
	put := func(b []byte, i int, v uint64) { binary.LittleEndian.PutUint64(b[i*8:], 0xC0<<56|v) }
	h, info = make([]byte, 512), make([]byte, 512)
	put(h, 0, FarmSignature)
	put(info, 0, 1)
	put(info, 2, chunk(serial[:4]))
	put(info, 3, chunk(serial[4:]))
	put(info, 19, uint64(poh))
	put(info, 23, uint64(cycles))
	put(info, 42, 2)
	put(info, 45, uint64('2')|uint64('3')<<8|uint64('4')<<16|uint64('8')<<24)
	return
}

func TestParseDevStats(t *testing.T) {
	d := ParseDevStats(map[int][]byte{
		1: devstatPage(1, map[int]int64{1: 919, 2: 4504, 3: 1000, 5: 2000}),
		3: devstatPage(3, map[int]int64{1: 4000, 2: 3900, 3: 1083, 4: 0}),
		4: devstatPage(4, map[int]int64{1: 2}),
		5: devstatPage(5, map[int]int64{1: 36, 4: 54, 5: -5, 10: 7, 11: 60}),
		7: devstatPage(7, map[int]int64{1: 12}),
	})
	if d == nil || *d.PowerOnHours != 4504 || *d.PowerOnResets != 919 || *d.HighestTemp != 54 || *d.LowestTemp != -5 ||
		*d.MaxOperatingTemp != 60 || *d.EnduranceUsedPercent != 12 || *d.HeadLoadEvents != 1083 ||
		*d.ReportedUncorrectable != 2 || *d.OverTempMinutes != 7 || *d.LogicalSectorsRead != 2000 {
		t.Fatalf("%+v", d)
	}
	if ParseDevStats(map[int][]byte{1: devstatPage(3, map[int]int64{2: 1})}) != nil {
		t.Error("a page with the wrong page number must be ignored")
	}
	invalid := devstatPage(1, map[int]int64{2: 5})
	invalid[2*8+7] = 0x80 // supported but not valid
	if ParseDevStats(map[int][]byte{1: invalid}) != nil {
		t.Error("values without the valid flag must be ignored")
	}
}

func TestParseFarm(t *testing.T) {
	h, info := farmPages(31234, 75, "ZL2ABCDE")
	f := ParseFarm(h, info)
	if f == nil || f.PowerOnHours != 31234 || f.PowerCycles != 75 || f.Serial != "ZL2ABCDE" ||
		f.Recording != "CMR" || f.Assembled != "2023, week 48" {
		t.Fatalf("%+v", f)
	}
	if ParseFarm(h, nil) != nil || ParseFarm(nil, info) != nil {
		t.Error("missing page")
	}
	h[0] = 0
	if ParseFarm(h, info) != nil {
		t.Error("invalid signature")
	}
}

func TestIsSeagate(t *testing.T) {
	for model, want := range map[string]bool{
		"ST4000DM004-2CV104": true, "ST18000NM000J-2TV103": true, "WDC WD120EDBZ-11B1HA0": false, "STORAGE X": false,
	} {
		if IsSeagate(model, "") != want {
			t.Errorf("IsSeagate(%q)", model)
		}
	}
	if !IsSeagate("unknown", "Seagate Exos X18") {
		t.Error("family prefix")
	}
}

// fakeGPL serves READ LOG EXT requests from a map keyed by log/page.
type fakeGPL struct {
	pages map[[2]int][]byte
	calls []string
}

func (f *fakeGPL) read(addr byte, page uint16, count int) ([]byte, error) {
	f.calls = append(f.calls, string(rune('A'+int(addr)%26))+string(rune('0'+int(page)%10)))
	if b, ok := f.pages[[2]int{int(addr), int(page)}]; ok && count == 1 {
		return b, nil
	}
	return nil, errors.New("not supported")
}

func TestCollectExtraLogs(t *testing.T) {
	dir := make([]byte, 512)
	binary.LittleEndian.PutUint16(dir[LogDevStats*2:], 8)
	binary.LittleEndian.PutUint16(dir[LogSeagateFARM*2:], 192)
	p0 := devstatPage(0, nil)
	p0[8] = 3
	copy(p0[9:], []byte{0, 1, 5})
	h, info := farmPages(100, 3, "ZL2ABCDE")
	g := &fakeGPL{pages: map[[2]int][]byte{
		{LogDirectory, 0}: dir, {LogDevStats, 0}: p0, {LogDevStats, 1}: devstatPage(1, map[int]int64{2: 100}),
		{LogDevStats, 5}: devstatPage(5, map[int]int64{4: 50}), {LogSeagateFARM, 0}: h, {LogSeagateFARM, 32}: info,
	}}
	logs, failed := map[string][]byte{}, map[string]string{}
	CollectExtraLogs(g.read, "ST4000DM004-2CV104", "", logs, failed)
	// Directory, devstat pages 0, 1, 5 and the two FARM pages.
	if len(logs) != 6 || logs[DevStatKey(3)] != nil || logs[RawLogDirectory] == nil {
		t.Fatalf("collected %d logs: %v", len(logs), keys(logs))
	}
	ds, farm := ParseExtraLogs(logs)
	if *ds.PowerOnHours != 100 || *ds.HighestTemp != 50 || farm.PowerOnHours != 100 {
		t.Error("decoded values")
	}
	if failed[RawExtErrorLog] != "not in the drive's log directory" {
		t.Errorf("missing extended log not recorded: %v", failed)
	}

	// Non-Seagate drives do not get FARM requests.
	logs = map[string][]byte{}
	CollectExtraLogs(g.read, "WDC WD120EDBZ", "", logs, map[string]string{})
	if logs[FarmHeaderKey] != nil {
		t.Error("FARM read on a non-Seagate drive")
	}
	// The extended error log: a bridge that refuses the long read gets page 0.
	binary.LittleEndian.PutUint16(dir[LogExtError*2:], 4)
	ext := make([]byte, SectorSize)
	fixChecksum(ext)
	g.pages[[2]int{LogExtError, 0}] = ext
	logs, failed = map[string][]byte{}, map[string]string{}
	CollectExtraLogs(g.read, "WDC WD120EDBZ", "", logs, failed)
	if string(logs[RawExtErrorLog]) != string(ext) || failed[RawExtErrorLog] != "" {
		t.Errorf("extended error log page 0 not read: %v", failed)
	}
	// Listed but refused: the reason is kept.
	delete(g.pages, [2]int{LogExtError, 0})
	logs, failed = map[string][]byte{}, map[string]string{}
	CollectExtraLogs(g.read, "WDC WD120EDBZ", "", logs, failed)
	if logs[RawExtErrorLog] != nil || failed[RawExtErrorLog] != "not supported" {
		t.Errorf("refused extended log: %v", failed)
	}
	// No GPL directory: nothing read, the reason kept, no panic.
	logs, failed = map[string][]byte{}, map[string]string{}
	CollectExtraLogs((&fakeGPL{}).read, "ST4000DM004", "", logs, failed)
	if len(logs) != 0 || failed[RawLogDirectory] != "not supported" || failed[RawExtErrorLog] == "" {
		t.Errorf("logs without directory: %v %v", keys(logs), failed)
	}
}

func keys(m map[string][]byte) (out []string) {
	for k := range m {
		out = append(out, k)
	}
	return
}

func TestSplitSMARTDevStats(t *testing.T) {
	buf := append(append(devstatPage(0, nil), devstatPage(1, map[int]int64{2: 7})...), make([]byte, 512)...)
	logs := map[string][]byte{}
	SplitSMARTDevStats(buf, logs)
	if len(logs) != 2 || logs[DevStatKey(2)] != nil {
		t.Errorf("pages: %v", keys(logs))
	}
	if ds, _ := ParseExtraLogs(logs); *ds.PowerOnHours != 7 {
		t.Error("decode after split")
	}
}

// ---- fuzzing -----------------------------------------------------------------------

func FuzzDecode(f *testing.F) {
	id := identify("WDC WD120EDBZ-11B1HA0", "S", 7200)
	f.Add(id, sector(attr(9, false, 100, 100, 1)), sector([]byte{9, 0}), make([]byte, 512))
	db := emptyDB()
	f.Fuzz(func(t *testing.T, ident, data, thresh, selftest []byte) {
		d, err := Decode(Sectors{Identify: ident, SmartData: data, Thresholds: thresh, SelfTestLog: selftest, ErrorLog: selftest,
			Logs: map[string][]byte{DevStatKey(1): data, FarmHeaderKey: thresh, FarmInfoKey: selftest, RawExtErrorLog: data}}, db)
		if err == nil && d == nil {
			t.Fatal("nil data without error")
		}
	})
}
