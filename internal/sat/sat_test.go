// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package sat

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
)

// ---- emulated adapter + drive ----------------------------------------------------

const epIn, epOut = 0x81, 0x02

// fakeAdapter emulates a USB-SATA bridge speaking Bulk-Only Transport with
// ATA PASS-THROUGH (16) in front of a drive whose sectors come from a real
// WD Elements 12 TB (internal/ata/testdata).
type fakeAdapter struct {
	sectors map[string][]byte // ata.Raw* and devstat keys
	logDir  []byte            // GPL directory

	// pending data-in and CSW of the current command
	dataIn []byte
	csw    []byte
	inData bool

	tag       uint32
	cdbs      [][]byte
	selfTests []byte
	resets    int
	clears    []byte
	sense     []byte

	// fault injection
	reject     func(cdb []byte) bool // CSW status 1
	stallData  bool                  // stall the data phase once
	stallCSW   bool                  // stall the CSW once
	badTag     bool
	phaseError bool
	shortCSW   bool
	shortData  bool
	outErr     error // error on the CBW
	inErr      error // error on the data phase
	cswErr     error // error on the CSW (after a possible stall)
	ctrlErr    error
	config     []byte
}

func loadElements(t *testing.T) map[string][]byte {
	t.Helper()
	b, err := os.ReadFile("../ata/testdata/wd-elements-12tb.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ Raw map[string]string }
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for k, v := range f.Raw {
		if out[k], err = base64.StdEncoding.DecodeString(v); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func newFakeAdapter(t *testing.T) *fakeAdapter {
	a := &fakeAdapter{sectors: loadElements(t), logDir: make([]byte, 512)}
	binary.LittleEndian.PutUint16(a.logDir[ata.LogDevStats*2:], 8) // 8 devstat pages
	a.config = botConfig()
	return a
}

// botConfig is a configuration descriptor with one BOT interface.
func botConfig() []byte {
	return concat(
		[]byte{9, 2, 32, 0, 1, 1, 0, 0x80, 50}, // configuration
		[]byte{9, 4, 0, 0, 2, 8, 6, 0x50, 0},   // interface 0: mass storage, SCSI, BOT
		[]byte{7, 5, epIn, 2, 0x00, 0x02, 0},   // bulk IN
		[]byte{7, 5, epOut, 2, 0x00, 0x02, 0},  // bulk OUT
	)
}

func concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func (a *fakeAdapter) Control(reqType, req uint8, val, idx uint16, buf []byte, _ time.Duration) (int, error) {
	if a.ctrlErr != nil {
		return 0, a.ctrlErr
	}
	switch {
	case reqType == 0x80 && req == 6 && val == 0x0200:
		return copy(buf, a.config), nil
	case reqType == 0x21 && req == 0xFF:
		a.resets++
		a.dataIn, a.csw, a.inData = nil, nil, false
		return 0, nil
	}
	return 0, fmt.Errorf("unexpected control request %02x/%02x", reqType, req)
}

func (a *fakeAdapter) ClearHalt(ep byte) error {
	a.clears = append(a.clears, ep)
	return nil
}

func (a *fakeAdapter) Bulk(ep byte, buf []byte, _ time.Duration) (int, error) {
	if ep == epOut {
		if a.outErr != nil {
			return 0, a.outErr
		}
		return a.handleCBW(buf)
	}
	if ep != epIn {
		return 0, fmt.Errorf("bulk on unknown endpoint %02x", ep)
	}
	if a.inData {
		a.inData = false
		if a.inErr != nil {
			return 0, a.inErr
		}
		if a.stallData {
			a.stallData = false
			return 0, fmt.Errorf("data: %w", ErrStall)
		}
		if a.shortData {
			return copy(buf[:100], a.dataIn), nil
		}
		return copy(buf, a.dataIn), nil
	}
	if a.stallCSW {
		a.stallCSW = false
		return 0, fmt.Errorf("csw: %w", ErrStall)
	}
	if a.cswErr != nil {
		return 0, a.cswErr
	}
	if a.csw == nil {
		return 0, errors.New("no CSW pending")
	}
	n := copy(buf, a.csw)
	if a.shortCSW {
		n = 12
	}
	a.csw = nil
	return n, nil
}

func (a *fakeAdapter) handleCBW(cbw []byte) (int, error) {
	if len(cbw) != 31 || binary.LittleEndian.Uint32(cbw) != cbwSignature {
		return 0, errors.New("bad CBW")
	}
	tag := binary.LittleEndian.Uint32(cbw[4:])
	length := binary.LittleEndian.Uint32(cbw[8:])
	cdb := append([]byte(nil), cbw[15:15+cbw[14]]...)
	a.cdbs = append(a.cdbs, cdb)

	status := byte(0)
	data, err := a.execute(cdb)
	if err != nil || (a.reject != nil && a.reject(cdb)) {
		status, data = 1, nil
		a.sense = []byte{0x70, 0, 0x05, 0, 0, 0, 0, 10, 0, 0, 0, 0, 0x24, 0x00, 0, 0, 0, 0} // ILLEGAL REQUEST, INVALID FIELD IN CDB
	}
	if length > 0 {
		if cbw[12] != 0x80 {
			return 0, errors.New("only data-in is emulated")
		}
		a.dataIn = make([]byte, length)
		copy(a.dataIn, data)
		a.inData = true
	}
	a.csw = make([]byte, 13)
	binary.LittleEndian.PutUint32(a.csw, cswSignature)
	if a.badTag {
		tag++
	}
	binary.LittleEndian.PutUint32(a.csw[4:], tag)
	a.csw[12] = status
	if a.phaseError {
		a.csw[12] = 2
	}
	return len(cbw), nil
}

var errUnsupported = errors.New("unsupported")

func (a *fakeAdapter) execute(cdb []byte) ([]byte, error) {
	if cdb[0] == 0x03 { // REQUEST SENSE
		s := a.sense
		a.sense = nil
		return s, nil
	}
	if cdb[0] != 0x85 {
		return nil, errUnsupported
	}
	cmd, feat, lbaLow := cdb[14], cdb[4], cdb[8]
	switch {
	case cmd == ata.CmdIdentify:
		return a.sectors[ata.RawIdentify], nil
	case cmd == ata.CmdSMART && (cdb[10] != ata.SMARTLBAMid || cdb[12] != ata.SMARTLBAHigh):
		return nil, errUnsupported
	case cmd == ata.CmdSMART && feat == ata.SMARTReadData:
		return a.sectors[ata.RawSmartData], nil
	case cmd == ata.CmdSMART && feat == ata.SMARTReadThresholds:
		return a.sectors[ata.RawThresholds], nil
	case cmd == ata.CmdSMART && feat == ata.SMARTReadLog && lbaLow == ata.LogSelfTest:
		return a.sectors[ata.RawSelfTestLog], nil
	case cmd == ata.CmdSMART && feat == ata.SMARTReadLog && lbaLow == ata.LogErrorSummary:
		return a.sectors[ata.RawErrorLog], nil
	case cmd == ata.CmdSMART && feat == ata.SMARTExecOffline:
		if cdb[1] != 3<<1 {
			return nil, errUnsupported
		}
		a.selfTests = append(a.selfTests, lbaLow)
		return nil, nil
	case cmd == ata.CmdReadLogExt:
		if cdb[1] != 4<<1|1 {
			return nil, errUnsupported
		}
		page := int(cdb[9])<<8 | int(cdb[10])
		switch lbaLow {
		case ata.LogDirectory:
			return a.logDir, nil
		case ata.LogDevStats:
			if b, ok := a.sectors[ata.DevStatKey(page)]; ok {
				return b, nil
			}
		}
	}
	return nil, errUnsupported
}

func (a *fakeAdapter) device() *Device {
	return &Device{T: a, Iface: Interface{0, epIn, epOut}}
}

func nolog(string, ...any) {}

// ---- tests ---------------------------------------------------------------------

func TestReadSectorsElements(t *testing.T) {
	a := newFakeAdapter(t)
	var logs []string
	s, err := a.device().ReadSectors(drivedb.New(""), func(f string, v ...any) { logs = append(logs, fmt.Sprintf(f, v...)) })
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string][]byte{
		ata.RawIdentify: s.Identify, ata.RawSmartData: s.SmartData, ata.RawThresholds: s.Thresholds,
		ata.RawSelfTestLog: s.SelfTestLog, ata.RawErrorLog: s.ErrorLog,
	} {
		if !bytes.Equal(got, a.sectors[name]) {
			t.Errorf("%s differs", name)
		}
	}
	for _, p := range []int{0, 1, 3, 4, 5, 7} {
		if want, ok := a.sectors[ata.DevStatKey(p)]; ok && !bytes.Equal(s.Logs[ata.DevStatKey(p)], want) {
			t.Errorf("devstat page %d differs", p)
		}
	}
	d, err := ata.Decode(s, drivedb.New(""))
	if err != nil {
		t.Fatal(err)
	}
	if d.PowerOnTime == nil || d.PowerOnTime.Hours != 4505 || d.DevStats == nil {
		t.Errorf("decoded %+v, devstats %+v", d.PowerOnTime, d.DevStats)
	}
	if len(logs) != 3 {
		t.Errorf("progress lines %q", logs)
	}
	if a.resets != 0 {
		t.Errorf("%d resets on a clean run", a.resets)
	}
}

func TestReadSectorsOptionalParts(t *testing.T) {
	a := newFakeAdapter(t)
	a.reject = func(cdb []byte) bool {
		return cdb[0] == 0x85 && (cdb[4] == ata.SMARTReadThresholds || cdb[4] == ata.SMARTReadLog || cdb[14] == ata.CmdReadLogExt)
	}
	s, err := a.device().ReadSectors(drivedb.New(""), nolog)
	if err != nil {
		t.Fatal(err)
	}
	if s.Thresholds != nil || s.SelfTestLog != nil || s.ErrorLog != nil || len(s.Logs) != 0 {
		t.Errorf("optional parts should be empty: %+v", s)
	}
	if s.SmartData == nil {
		t.Error("SMART data missing")
	}
}

func TestReadSectorsBadThresholdChecksum(t *testing.T) {
	a := newFakeAdapter(t)
	a.sectors[ata.RawThresholds] = append([]byte(nil), a.sectors[ata.RawThresholds]...)
	a.sectors[ata.RawThresholds][100]++
	s, err := a.device().ReadSectors(drivedb.New(""), nolog)
	if err != nil || s.Thresholds != nil {
		t.Errorf("corrupt thresholds kept: %v", err)
	}
}

func TestReadSectorsFailures(t *testing.T) {
	setWord := func(b []byte, w int, v uint16) []byte {
		b = append([]byte(nil), b...)
		binary.LittleEndian.PutUint16(b[w*2:], v)
		fixChecksum(b)
		return b
	}
	cases := []struct {
		name     string
		mutate   func(a *fakeAdapter)
		want     string
		identity bool // identify data returned with the error
	}{
		{"no pass-through", func(a *fakeAdapter) { a.reject = func([]byte) bool { return true } }, "does not support ATA PASS-THROUGH", false},
		{"corrupt identify", func(a *fakeAdapter) {
			b := append([]byte(nil), a.sectors[ata.RawIdentify]...)
			b[20]++
			a.sectors[ata.RawIdentify] = b
		}, "identify data", false},
		{"smart unsupported", func(a *fakeAdapter) { a.sectors[ata.RawIdentify] = setWord(a.sectors[ata.RawIdentify], 82, 0) }, "does not support SMART", true},
		{"smart disabled", func(a *fakeAdapter) { a.sectors[ata.RawIdentify] = setWord(a.sectors[ata.RawIdentify], 85, 0) }, "SMART is disabled", true},
		{"read data rejected", func(a *fakeAdapter) {
			a.reject = func(cdb []byte) bool { return cdb[0] == 0x85 && cdb[4] == ata.SMARTReadData && cdb[14] == ata.CmdSMART }
		}, "SMART READ DATA", true},
		{"corrupt smart data", func(a *fakeAdapter) {
			b := append([]byte(nil), a.sectors[ata.RawSmartData]...)
			b[10]++
			a.sectors[ata.RawSmartData] = b
		}, "checksum", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newFakeAdapter(t)
			c.mutate(a)
			s, err := a.device().ReadSectors(drivedb.New(""), nolog)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if (s.Identify != nil) != c.identity {
				t.Errorf("identify returned = %v", s.Identify != nil)
			}
		})
	}
}

func fixChecksum(b []byte) {
	var sum byte
	for _, c := range b[:511] {
		sum += c
	}
	b[511] = -sum
}

func TestRejectedCommandCarriesSense(t *testing.T) {
	a := newFakeAdapter(t)
	a.reject = func(cdb []byte) bool { return cdb[0] == 0x85 }
	_, err := a.device().SMARTIn(ata.SMARTReadData, 0)
	if !errors.Is(err, ErrCommandFailed) || !strings.Contains(err.Error(), "Sense 5/24/00") {
		t.Errorf("err = %v", err)
	}
	err = a.device().StartSelfTest(ata.SelfTestShort)
	if !errors.Is(err, ErrCommandFailed) || !strings.Contains(err.Error(), "Sense 5/24/00") {
		t.Errorf("non-data err = %v", err)
	}
}

func TestStartSelfTest(t *testing.T) {
	a := newFakeAdapter(t)
	dev := a.device()
	for _, sub := range []byte{ata.SelfTestShort, ata.SelfTestExtended, ata.SelfTestAbort} {
		if err := dev.StartSelfTest(sub); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(a.selfTests, []byte{1, 2, 0x7F}) {
		t.Errorf("self-tests %v", a.selfTests)
	}
	last := a.cdbs[len(a.cdbs)-1]
	if last[2] != 0 {
		t.Errorf("non-data command must not request a transfer: % x", last)
	}
}

func TestPassThroughCDBs(t *testing.T) {
	in := PassThroughIn(TaskFile{ata.CmdSMART, ata.SMARTReadLog, ata.LogSelfTest, ata.SMARTLBAMid, ata.SMARTLBAHigh}, 1)
	want := []byte{0x85, 0x08, 0x0E, 0, 0xD5, 0, 1, 0, 0x06, 0, 0x4F, 0, 0xC2, 0, 0xB0, 0}
	if !bytes.Equal(in, want) {
		t.Errorf("data-in CDB\n got % x\nwant % x", in, want)
	}
	ext := PassThroughReadLogExt(ata.LogSeagateFARM, 0x0102, 0x0304)
	want = []byte{0x85, 0x09, 0x0E, 0, 0, 0x03, 0x04, 0, 0xA6, 0x01, 0x02, 0, 0, 0, 0x2F, 0}
	if !bytes.Equal(ext, want) {
		t.Errorf("READ LOG EXT CDB\n got % x\nwant % x", ext, want)
	}
	nd := PassThroughNonData(TaskFile{ata.CmdSMART, ata.SMARTExecOffline, 2, ata.SMARTLBAMid, ata.SMARTLBAHigh})
	want = []byte{0x85, 0x06, 0, 0, 0xD4, 0, 0, 0, 2, 0, 0x4F, 0, 0xC2, 0, 0xB0, 0}
	if !bytes.Equal(nd, want) {
		t.Errorf("non-data CDB\n got % x\nwant % x", nd, want)
	}
}

func TestCommandTagsIncrease(t *testing.T) {
	a := newFakeAdapter(t)
	dev := a.device()
	for i := 0; i < 3; i++ {
		if _, err := dev.SMARTIn(ata.SMARTReadData, 0); err != nil {
			t.Fatal(err)
		}
	}
	if dev.tag != 3 {
		t.Errorf("tag %d", dev.tag)
	}
}

func TestCommandRecovery(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(a *fakeAdapter)
		wantErr string // "" = success
		resets  int
		clears  int
	}{
		{"data stall is cleared, CSW read, missing data reported", func(a *fakeAdapter) { a.stallData = true }, "less data", 0, 1},
		{"short data phase", func(a *fakeAdapter) { a.shortData = true }, "100 of 512", 0, 0},
		{"CSW stall is cleared and retried", func(a *fakeAdapter) { a.stallCSW = true }, "", 0, 1},
		{"wrong tag", func(a *fakeAdapter) { a.badTag = true }, "CSW", 1, 2},
		{"short CSW", func(a *fakeAdapter) { a.shortCSW = true }, "CSW", 1, 2},
		{"phase error", func(a *fakeAdapter) { a.phaseError = true }, "phase error", 1, 2},
		{"CBW fails", func(a *fakeAdapter) { a.outErr = errors.New("io") }, "io", 1, 2},
		{"data phase fails", func(a *fakeAdapter) { a.inErr = errors.New("timeout") }, "timeout", 1, 2},
		{"CSW fails", func(a *fakeAdapter) { a.cswErr = errors.New("no device") }, "no device", 1, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := newFakeAdapter(t)
			c.mutate(a)
			data, err := a.device().SMARTIn(ata.SMARTReadData, 0)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("err = %v", err)
			case c.wantErr == "" && !bytes.Equal(data, a.sectors[ata.RawSmartData]):
				t.Error("data differs")
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("err = %v, want %q", err, c.wantErr)
			}
			if a.resets != c.resets || len(a.clears) != c.clears {
				t.Errorf("resets %d clears %v; want %d, %d", a.resets, a.clears, c.resets, c.clears)
			}
		})
	}
}

func TestCommandArguments(t *testing.T) {
	dev := newFakeAdapter(t).device()
	if err := dev.Command(nil, nil, time.Second); err == nil {
		t.Error("empty CDB accepted")
	}
	if err := dev.Command(make([]byte, 17), nil, time.Second); err == nil {
		t.Error("17-byte CDB accepted")
	}
	if _, err := dev.ATAIn(TaskFile{}, 0, time.Second); err == nil {
		t.Error("zero sectors accepted")
	}
	if _, err := dev.ATAIn(TaskFile{}, 256, time.Second); err == nil {
		t.Error("256 sectors accepted (count is 8 bits)")
	}
	if _, err := dev.ReadLogExt(0, 0, 0); err == nil {
		t.Error("zero log sectors accepted")
	}
	if _, err := dev.ReadLogExt(0, 0, 0x10000); err == nil {
		t.Error("too many log sectors accepted")
	}
}

func TestFormatSense(t *testing.T) {
	cases := map[string][]byte{
		"Sense 5/24/00": {0x70, 0, 0x05, 0, 0, 0, 0, 10, 0, 0, 0, 0, 0x24, 0x00},
		"Sense 3/11/04": {0x72, 0x03, 0x11, 0x04},
		"":              {0x70, 0, 5},
	}
	for want, b := range cases {
		if got := FormatSense(b); got != want {
			t.Errorf("FormatSense(% x) = %q, want %q", b, got, want)
		}
	}
	if FormatSense([]byte{0x7F, 1, 2, 3, 4}) != "" || FormatSense(nil) != "" {
		t.Error("unknown format decoded")
	}
}

func TestSenseUnavailable(t *testing.T) {
	a := newFakeAdapter(t)
	a.reject = func([]byte) bool { return true } // REQUEST SENSE is rejected too
	_, err := a.device().SMARTIn(ata.SMARTReadData, 0)
	if !errors.Is(err, ErrCommandFailed) || strings.Contains(err.Error(), "Sense") {
		t.Errorf("err = %v", err)
	}
}

func TestFindBOTInterface(t *testing.T) {
	cfgHdr := []byte{9, 2, 0, 0, 2, 1, 0, 0x80, 50}
	uasAlt := concat(
		[]byte{9, 4, 0, 1, 4, 8, 6, 0x62, 0}, // alt 1: UAS
		[]byte{7, 5, 0x83, 2, 0, 2, 0},
		[]byte{7, 5, 0x04, 2, 0, 2, 0},
	)
	hid := concat([]byte{9, 4, 0, 0, 1, 3, 0, 0, 0}, []byte{7, 5, 0x85, 3, 8, 0, 10})
	cases := []struct {
		name string
		cfg  []byte
		want Interface
		err  error
	}{
		{"plain BOT", botConfig(), Interface{0, epIn, epOut}, nil},
		{"BOT with UAS alternate", concat(cfgHdr, []byte{9, 4, 0, 0, 2, 8, 6, 0x50, 0}, []byte{7, 5, 0x81, 2, 0, 2, 0}, []byte{7, 5, 0x02, 2, 0, 2, 0}, uasAlt), Interface{0, 0x81, 0x02}, nil},
		{"BOT on interface 1 after HID", concat(cfgHdr, hid, []byte{9, 4, 1, 0, 2, 8, 6, 0x50, 0}, []byte{7, 5, 0x86, 2, 0, 2, 0}, []byte{7, 5, 0x07, 2, 0, 2, 0}), Interface{1, 0x86, 0x07}, nil},
		{"interrupt endpoints ignored", concat(cfgHdr, []byte{9, 4, 0, 0, 3, 8, 6, 0x50, 0}, []byte{7, 5, 0x83, 3, 8, 0, 1}, []byte{7, 5, 0x81, 2, 0, 2, 0}, []byte{7, 5, 0x02, 2, 0, 2, 0}), Interface{0, 0x81, 0x02}, nil},
		{"UAS only", concat(cfgHdr, uasAlt), Interface{}, ErrUASOnly},
		{"no mass storage", concat(cfgHdr, hid), Interface{}, ErrNoBOT},
		{"BOT without OUT endpoint", concat(cfgHdr, []byte{9, 4, 0, 0, 1, 8, 6, 0x50, 0}, []byte{7, 5, 0x81, 2, 0, 2, 0}), Interface{}, ErrNoBOT},
		{"endpoints do not mix across interfaces", concat(cfgHdr,
			[]byte{9, 4, 0, 0, 1, 8, 6, 0x50, 0}, []byte{7, 5, 0x81, 2, 0, 2, 0},
			[]byte{9, 4, 1, 0, 1, 8, 6, 0x50, 0}, []byte{7, 5, 0x02, 2, 0, 2, 0}), Interface{}, ErrNoBOT},
		{"truncated descriptor", concat(cfgHdr, []byte{9, 4, 0, 0, 2, 8, 6, 0x50, 0}, []byte{7, 5, 0x81}), Interface{}, ErrNoBOT},
		{"zero length stops parsing", concat(cfgHdr, []byte{0, 4}, []byte{9, 4, 0, 0, 2, 8, 6, 0x50, 0}), Interface{}, ErrNoBOT},
		{"empty", nil, Interface{}, ErrNoBOT},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := FindBOTInterface(c.cfg)
			if !errors.Is(err, c.err) || got != c.want {
				t.Errorf("got %+v, %v; want %+v, %v", got, err, c.want, c.err)
			}
		})
	}
}

func FuzzFindBOTInterface(f *testing.F) {
	f.Add(botConfig())
	f.Fuzz(func(t *testing.T, cfg []byte) {
		iface, err := FindBOTInterface(cfg)
		if err == nil && (iface.In&0x80 == 0 || iface.Out&0x80 != 0) {
			t.Errorf("bad endpoints %+v", iface)
		}
	})
}

func TestUnsupported(t *testing.T) {
	db := drivedb.New("")
	if got := Unsupported(nil, db); got != "not a USB disk" {
		t.Errorf("nil: %q", got)
	}
	if got := Unsupported(&disk.USB{VendorID: 0x0bda, ProductID: 0x9210}, db); !strings.Contains(got, "Realtek RTL9210") {
		t.Errorf("Realtek: %q", got)
	}
	if got := Unsupported(&disk.USB{VendorID: 0x1058, ProductID: 0x25a3}, db); got != "" {
		t.Errorf("WD Elements: %q", got)
	}
	// A drivedb entry marked as SAT wins over the fallback list.
	db = drivedb.New(`{ "USB: Some SATA box; JMicron", "0x152d:0x0583", "", "", "-d sat" },`)
	if got := Unsupported(&disk.USB{VendorID: 0x152d, ProductID: 0x0583}, db); got != "" {
		t.Errorf("SAT entry: %q", got)
	}
	db = drivedb.New(`{ "USB: ; ", "0x1234:0x5678", "", "", "-d sntjmicron" },`)
	if got := Unsupported(&disk.USB{VendorID: 0x1234, ProductID: 0x5678}, db); !strings.Contains(got, "1234:5678") {
		t.Errorf("unnamed bridge: %q", got)
	}
}
