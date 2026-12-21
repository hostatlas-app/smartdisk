// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package sat_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/sat/sattest"
)

func nolog(string, ...any) {}

// ---- tests ---------------------------------------------------------------------

func TestReadSectorsElements(t *testing.T) {
	a := sattest.New(t)
	var logs []string
	s, err := a.Device().ReadSectors(drivedb.New(""), func(f string, v ...any) { logs = append(logs, fmt.Sprintf(f, v...)) })
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string][]byte{
		ata.RawIdentify: s.Identify, ata.RawSmartData: s.SmartData, ata.RawThresholds: s.Thresholds,
		ata.RawSelfTestLog: s.SelfTestLog, ata.RawErrorLog: s.ErrorLog,
	} {
		if !bytes.Equal(got, a.Sectors[name]) {
			t.Errorf("%s differs", name)
		}
	}
	for _, p := range []int{0, 1, 3, 4, 5, 7} {
		if want, ok := a.Sectors[ata.DevStatKey(p)]; ok && !bytes.Equal(s.Logs[ata.DevStatKey(p)], want) {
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
	if a.Resets != 0 {
		t.Errorf("%d resets on a clean run", a.Resets)
	}
}

func TestReadSectorsExtendedErrorLog(t *testing.T) {
	a := sattest.New(t)
	binary.LittleEndian.PutUint16(a.LogDir[ata.LogExtError*2:], 2)
	log := make([]byte, 2*ata.SectorSize)
	log[0], log[ata.SectorSize] = 1, 1
	binary.LittleEndian.PutUint16(log[2:], 1)   // newest: slot 1
	binary.LittleEndian.PutUint16(log[500:], 3) // three errors since manufacture
	e := log[4:]
	e[12] = 0x60                                  // READ FPDMA QUEUED
	e[90+1], e[90+4], e[90+11] = 0x40, 0x2A, 0x51 // UNC at LBA 0x2a
	binary.LittleEndian.PutUint16(e[90+32:], 812)
	fixChecksum(log[:ata.SectorSize])
	fixChecksum(log[ata.SectorSize:])
	a.Sectors[ata.RawExtErrorLog] = log

	s, err := a.Device().ReadSectors(drivedb.New(""), func(string, ...any) {})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(s.Logs[ata.RawExtErrorLog], log) {
		t.Fatalf("read %d bytes of the extended error log, want both pages", len(s.Logs[ata.RawExtErrorLog]))
	}
	d, err := ata.Decode(s, drivedb.New(""))
	if err != nil {
		t.Fatal(err)
	}
	got := d.ErrorLogEntries()
	if d.ErrorLogCount() != 3 || len(got) != 1 || got[0].LifetimeHours != 812 || got[0].CompletionRegisters.LBA != 0x2A ||
		got[0].PreviousCommands[0].CommandName != "READ FPDMA QUEUED" {
		t.Errorf("count %d, entries %+v", d.ErrorLogCount(), got)
	}
}

func TestReadSectorsOptionalParts(t *testing.T) {
	a := sattest.New(t)
	a.Reject = func(cdb []byte) bool {
		return cdb[0] == 0x85 && (cdb[4] == ata.SMARTReadThresholds || cdb[4] == ata.SMARTReadLog || cdb[14] == ata.CmdReadLogExt)
	}
	s, err := a.Device().ReadSectors(drivedb.New(""), nolog)
	if err != nil {
		t.Fatal(err)
	}
	if s.Thresholds != nil || s.SelfTestLog != nil || s.ErrorLog != nil || len(s.Logs) != 0 {
		t.Errorf("optional parts should be empty: %+v", s)
	}
	if s.SmartData == nil {
		t.Error("SMART data missing")
	}
	// Why each log is missing is kept – and explains the missing error log.
	for _, k := range []string{ata.RawSelfTestLog, ata.RawErrorLog, ata.RawLogDirectory, ata.RawExtErrorLog} {
		if s.Failed[k] == "" {
			t.Errorf("no reason for %s: %v", k, s.Failed)
		}
	}
	d, err := ata.Decode(s, drivedb.New(""))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.ErrorLogProblem, "SMART READ LOG 0x01: ") ||
		!strings.Contains(d.ErrorLogProblem, "; READ LOG EXT 0x03: the log directory could not be read") {
		t.Errorf("error log problem: %q", d.ErrorLogProblem)
	}
	if d.ReadErrors[ata.RawErrorLog] == "" {
		t.Errorf("read errors not kept: %v", d.ReadErrors)
	}
}

// A drive that returns its logs has no read errors and no problem.
func TestReadSectorsNoFailures(t *testing.T) {
	s, err := sattest.New(t).Device().ReadSectors(drivedb.New(""), nolog)
	if err != nil {
		t.Fatal(err)
	}
	if s.Failed[ata.RawErrorLog] != "" || s.Failed[ata.RawSelfTestLog] != "" {
		t.Errorf("unexpected failures: %v", s.Failed)
	}
}

func TestReadSectorsBadThresholdChecksum(t *testing.T) {
	a := sattest.New(t)
	a.Sectors[ata.RawThresholds] = append([]byte(nil), a.Sectors[ata.RawThresholds]...)
	a.Sectors[ata.RawThresholds][100]++
	s, err := a.Device().ReadSectors(drivedb.New(""), nolog)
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
		mutate   func(a *sattest.Adapter)
		want     string
		identity bool // identify data returned with the error
	}{
		{"no pass-through", func(a *sattest.Adapter) { a.Reject = func([]byte) bool { return true } }, "does not support ATA PASS-THROUGH", false},
		{"corrupt identify", func(a *sattest.Adapter) {
			b := append([]byte(nil), a.Sectors[ata.RawIdentify]...)
			b[20]++
			a.Sectors[ata.RawIdentify] = b
		}, "identify data", false},
		{"smart unsupported", func(a *sattest.Adapter) { a.Sectors[ata.RawIdentify] = setWord(a.Sectors[ata.RawIdentify], 82, 0) }, "does not support SMART", true},
		{"smart disabled", func(a *sattest.Adapter) { a.Sectors[ata.RawIdentify] = setWord(a.Sectors[ata.RawIdentify], 85, 0) }, "SMART is disabled", true},
		{"read data rejected", func(a *sattest.Adapter) {
			a.Reject = func(cdb []byte) bool { return cdb[0] == 0x85 && cdb[4] == ata.SMARTReadData && cdb[14] == ata.CmdSMART }
		}, "SMART READ DATA", true},
		{"corrupt smart data", func(a *sattest.Adapter) {
			b := append([]byte(nil), a.Sectors[ata.RawSmartData]...)
			b[10]++
			a.Sectors[ata.RawSmartData] = b
		}, "checksum", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := sattest.New(t)
			c.mutate(a)
			s, err := a.Device().ReadSectors(drivedb.New(""), nolog)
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
	a := sattest.New(t)
	a.Reject = func(cdb []byte) bool { return cdb[0] == 0x85 }
	_, err := a.Device().SMARTIn(ata.SMARTReadData, 0)
	if !errors.Is(err, sat.ErrCommandFailed) || !strings.Contains(err.Error(), "Sense 5/24/00") {
		t.Errorf("err = %v", err)
	}
	err = a.Device().StartSelfTest(ata.SelfTestShort)
	if !errors.Is(err, sat.ErrCommandFailed) || !strings.Contains(err.Error(), "Sense 5/24/00") {
		t.Errorf("non-data err = %v", err)
	}
}

func TestStartSelfTest(t *testing.T) {
	a := sattest.New(t)
	dev := a.Device()
	for _, sub := range []byte{ata.SelfTestShort, ata.SelfTestExtended, ata.SelfTestAbort} {
		if err := dev.StartSelfTest(sub); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(a.SelfTests, []byte{1, 2, 0x7F}) {
		t.Errorf("self-tests %v", a.SelfTests)
	}
	last := a.CDBs[len(a.CDBs)-1]
	if last[2] != 0 {
		t.Errorf("non-data command must not request a transfer: % x", last)
	}
}

func TestPassThroughCDBs(t *testing.T) {
	in := sat.PassThroughIn(sat.TaskFile{ata.CmdSMART, ata.SMARTReadLog, ata.LogSelfTest, ata.SMARTLBAMid, ata.SMARTLBAHigh}, 1)
	want := []byte{0x85, 0x08, 0x0E, 0, 0xD5, 0, 1, 0, 0x06, 0, 0x4F, 0, 0xC2, 0, 0xB0, 0}
	if !bytes.Equal(in, want) {
		t.Errorf("data-in CDB\n got % x\nwant % x", in, want)
	}
	ext := sat.PassThroughReadLogExt(ata.LogSeagateFARM, 0x0102, 0x0304)
	want = []byte{0x85, 0x09, 0x0E, 0, 0, 0x03, 0x04, 0, 0xA6, 0x01, 0x02, 0, 0, 0, 0x2F, 0}
	if !bytes.Equal(ext, want) {
		t.Errorf("READ LOG EXT CDB\n got % x\nwant % x", ext, want)
	}
	nd := sat.PassThroughNonData(sat.TaskFile{ata.CmdSMART, ata.SMARTExecOffline, 2, ata.SMARTLBAMid, ata.SMARTLBAHigh})
	want = []byte{0x85, 0x06, 0, 0, 0xD4, 0, 0, 0, 2, 0, 0x4F, 0, 0xC2, 0, 0xB0, 0}
	if !bytes.Equal(nd, want) {
		t.Errorf("non-data CDB\n got % x\nwant % x", nd, want)
	}
}

func TestCommandTagsIncrease(t *testing.T) {
	a := sattest.New(t)
	dev := a.Device()
	for i := 0; i < 3; i++ {
		if _, err := dev.SMARTIn(ata.SMARTReadData, 0); err != nil {
			t.Fatal(err)
		}
	}
	if len(a.Tags) != 3 || a.Tags[0] != 1 || a.Tags[2] != 3 {
		t.Errorf("tags %v", a.Tags)
	}
}

func TestCommandRecovery(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(a *sattest.Adapter)
		wantErr string // "" = success
		resets  int
		clears  int
	}{
		{"data stall is cleared, CSW read, missing data reported", func(a *sattest.Adapter) { a.StallData = true }, "less data", 0, 1},
		{"short data phase", func(a *sattest.Adapter) { a.ShortData = true }, "100 of 512", 0, 0},
		{"CSW stall is cleared and retried", func(a *sattest.Adapter) { a.StallCSW = true }, "", 0, 1},
		{"wrong tag", func(a *sattest.Adapter) { a.BadTag = true }, "CSW", 1, 2},
		{"short CSW", func(a *sattest.Adapter) { a.ShortCSW = true }, "CSW", 1, 2},
		{"phase error", func(a *sattest.Adapter) { a.PhaseError = true }, "phase error", 1, 2},
		{"CBW fails", func(a *sattest.Adapter) { a.OutErr = errors.New("io") }, "io", 1, 2},
		{"data phase fails", func(a *sattest.Adapter) { a.InErr = errors.New("timeout") }, "timeout", 1, 2},
		{"CSW fails", func(a *sattest.Adapter) { a.CSWErr = errors.New("no device") }, "no device", 1, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := sattest.New(t)
			c.mutate(a)
			data, err := a.Device().SMARTIn(ata.SMARTReadData, 0)
			switch {
			case c.wantErr == "" && err != nil:
				t.Fatalf("err = %v", err)
			case c.wantErr == "" && !bytes.Equal(data, a.Sectors[ata.RawSmartData]):
				t.Error("data differs")
			case c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)):
				t.Fatalf("err = %v, want %q", err, c.wantErr)
			}
			if a.Resets != c.resets || len(a.Clears) != c.clears {
				t.Errorf("resets %d clears %v; want %d, %d", a.Resets, a.Clears, c.resets, c.clears)
			}
		})
	}
}

func TestCommandArguments(t *testing.T) {
	dev := sattest.New(t).Device()
	if err := dev.Command(nil, nil, time.Second); err == nil {
		t.Error("empty CDB accepted")
	}
	if err := dev.Command(make([]byte, 16), make([]byte, sat.MaxTransfer+1), time.Second); err == nil {
		t.Error("transfer above MaxTransfer accepted")
	}
	if err := dev.Command(make([]byte, 17), nil, time.Second); err == nil {
		t.Error("17-byte CDB accepted")
	}
	if _, err := dev.ATAIn(sat.TaskFile{}, 0, time.Second); err == nil {
		t.Error("zero sectors accepted")
	}
	if _, err := dev.ATAIn(sat.TaskFile{}, 256, time.Second); err == nil {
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
		if got := sat.FormatSense(b); got != want {
			t.Errorf("sat.FormatSense(% x) = %q, want %q", b, got, want)
		}
	}
	if sat.FormatSense([]byte{0x7F, 1, 2, 3, 4}) != "" || sat.FormatSense(nil) != "" {
		t.Error("unknown format decoded")
	}
}

// ataStatusSense is descriptor-format sense data with an ATA Status Return
// descriptor: ABORTED COMMAND, status 51h (DRDY, DSC, ERR), error 04h.
func ataStatusSense(status, errReg byte) []byte {
	return []byte{
		0x72, 0x0B, 0x00, 0x00, 0, 0, 0, 14,
		0x09, 0x0C, 0x00, errReg, 0, 0, 0, 0, 0, 0, 0, 0, 0x40, status,
	}
}

func TestFormatSenseATARegisters(t *testing.T) {
	const abrt = "ATA status 51 error 04: command aborted (ABRT)"
	cases := []struct {
		name, want string
		sense      []byte
	}{
		{"descriptor ABRT", "Sense B/00/00, " + abrt, ataStatusSense(0x51, 0x04)},
		{"descriptor UNC", "Sense B/00/00, ATA status 51 error 40: UNC", ataStatusSense(0x51, 0x40)},
		{"no ERR bit", "Sense B/00/00, ATA status 50 error 00: no error bit set", ataStatusSense(0x50, 0x00)},
		{"other descriptor first", "Sense B/00/00, " + abrt, append(
			[]byte{0x72, 0x0B, 0x00, 0x00, 0, 0, 0, 18, 0x02, 0x02, 0xAA, 0xBB},
			ataStatusSense(0x51, 0x04)[8:]...)},
		// fixed format, ASC/ASCQ 00/1D: ERROR and STATUS in INFORMATION
		{"fixed 00/1D", "Sense 0/00/1D, " + abrt, []byte{
			0x70, 0, 0x00, 0x04, 0x51, 0x40, 0x00, 10, 0, 0, 0, 0, 0x00, 0x1D, 0, 0, 0, 0,
		}},
		// fixed format without 00/1D: the INFORMATION field is not ATA
		{"fixed other", "Sense 5/44/00", []byte{
			0x70, 0, 0x05, 0x04, 0x51, 0, 0, 10, 0, 0, 0, 0, 0x44, 0x00, 0, 0, 0, 0,
		}},
	}
	for _, c := range cases {
		if got := sat.FormatSense(c.sense); got != c.want {
			t.Errorf("%s: sat.FormatSense = %q, want %q", c.name, got, c.want)
		}
	}
	// truncated or malformed descriptors never index past the data
	for _, b := range [][]byte{
		{0x72, 0x0B, 0, 0, 0, 0, 0, 14, 0x09, 0x0C, 0, 4},
		{0x72, 0x0B, 0, 0, 0, 0, 0, 200, 0x09},
		{0x72, 0x0B, 0, 0, 0, 0, 0, 4, 0x09, 0xFF, 0, 0},
	} {
		if _, _, ok := sat.ATARegisters(b); ok {
			t.Errorf("sat.ATARegisters(% x) found registers", b)
		}
	}
}

func TestRejectedCommandCarriesATARegisters(t *testing.T) {
	a := sattest.New(t)
	a.Reject = func(cdb []byte) bool { return cdb[0] == 0x85 }
	a.RejectSense = ataStatusSense(0x51, 0x04)
	_, err := a.Device().SMARTIn(ata.SMARTReadData, 0)
	if !errors.Is(err, sat.ErrCommandFailed) || !strings.HasSuffix(err.Error(), "(Sense B/00/00, ATA status 51 error 04: command aborted (ABRT))") {
		t.Errorf("err = %v", err)
	}
}

func TestSenseUnavailable(t *testing.T) {
	a := sattest.New(t)
	a.Reject = func([]byte) bool { return true } // REQUEST SENSE is rejected too
	_, err := a.Device().SMARTIn(ata.SMARTReadData, 0)
	if !errors.Is(err, sat.ErrCommandFailed) || strings.Contains(err.Error(), "Sense") {
		t.Errorf("err = %v", err)
	}
}

func TestFindBOTInterface(t *testing.T) {
	cfgHdr := []byte{9, 2, 0, 0, 2, 1, 0, 0x80, 50}
	uasAlt := sattest.Concat(
		[]byte{9, 4, 0, 1, 4, 8, 6, 0x62, 0}, // alt 1: UAS
		[]byte{7, 5, 0x83, 2, 0, 2, 0},
		[]byte{7, 5, 0x04, 2, 0, 2, 0},
	)
	hid := sattest.Concat([]byte{9, 4, 0, 0, 1, 3, 0, 0, 0}, []byte{7, 5, 0x85, 3, 8, 0, 10})
	cases := []struct {
		name string
		cfg  []byte
		want sat.Interface
		err  error
	}{
		{"plain BOT", sattest.BOTConfig(), sat.Interface{Number: 0, In: sattest.EpIn, Out: sattest.EpOut}, nil},
		{"BOT with UAS alternate", sattest.Concat(cfgHdr, []byte{9, 4, 0, 0, 2, 8, 6, 0x50, 0}, []byte{7, 5, 0x81, 2, 0, 2, 0}, []byte{7, 5, 0x02, 2, 0, 2, 0}, uasAlt), sat.Interface{Number: 0, In: 0x81, Out: 0x02, UAS: true}, nil},
		{"BOT on interface 1 after HID", sattest.Concat(cfgHdr, hid, []byte{9, 4, 1, 0, 2, 8, 6, 0x50, 0}, []byte{7, 5, 0x86, 2, 0, 2, 0}, []byte{7, 5, 0x07, 2, 0, 2, 0}), sat.Interface{Number: 1, In: 0x86, Out: 0x07}, nil},
		{"interrupt endpoints ignored", sattest.Concat(cfgHdr, []byte{9, 4, 0, 0, 3, 8, 6, 0x50, 0}, []byte{7, 5, 0x83, 3, 8, 0, 1}, []byte{7, 5, 0x81, 2, 0, 2, 0}, []byte{7, 5, 0x02, 2, 0, 2, 0}), sat.Interface{Number: 0, In: 0x81, Out: 0x02}, nil},
		{"UAS on another interface does not count", sattest.Concat(cfgHdr, []byte{9, 4, 0, 0, 2, 8, 6, 0x50, 0}, []byte{7, 5, 0x81, 2, 0, 2, 0},
			[]byte{7, 5, 0x02, 2, 0, 2, 0}, []byte{9, 4, 1, 1, 4, 8, 6, 0x62, 0}), sat.Interface{Number: 0, In: 0x81, Out: 0x02}, nil},
		{"UAS only", sattest.Concat(cfgHdr, uasAlt), sat.Interface{}, sat.ErrUASOnly},
		{"no mass storage", sattest.Concat(cfgHdr, hid), sat.Interface{}, sat.ErrNoBOT},
		{"BOT without OUT endpoint", sattest.Concat(cfgHdr, []byte{9, 4, 0, 0, 1, 8, 6, 0x50, 0}, []byte{7, 5, 0x81, 2, 0, 2, 0}), sat.Interface{}, sat.ErrNoBOT},
		{"endpoints do not mix across interfaces", sattest.Concat(cfgHdr,
			[]byte{9, 4, 0, 0, 1, 8, 6, 0x50, 0}, []byte{7, 5, 0x81, 2, 0, 2, 0},
			[]byte{9, 4, 1, 0, 1, 8, 6, 0x50, 0}, []byte{7, 5, 0x02, 2, 0, 2, 0}), sat.Interface{}, sat.ErrNoBOT},
		{"truncated descriptor", sattest.Concat(cfgHdr, []byte{9, 4, 0, 0, 2, 8, 6, 0x50, 0}, []byte{7, 5, 0x81}), sat.Interface{}, sat.ErrNoBOT},
		{"zero length stops parsing", sattest.Concat(cfgHdr, []byte{0, 4}, []byte{9, 4, 0, 0, 2, 8, 6, 0x50, 0}), sat.Interface{}, sat.ErrNoBOT},
		{"empty", nil, sat.Interface{}, sat.ErrNoBOT},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := sat.FindBOTInterface(c.cfg)
			if !errors.Is(err, c.err) || got != c.want {
				t.Errorf("got %+v, %v; want %+v, %v", got, err, c.want, c.err)
			}
		})
	}
}

func FuzzFindBOTInterface(f *testing.F) {
	f.Add(sattest.BOTConfig())
	f.Fuzz(func(t *testing.T, cfg []byte) {
		iface, err := sat.FindBOTInterface(cfg)
		if err == nil && (iface.In&0x80 == 0 || iface.Out&0x80 != 0) {
			t.Errorf("bad endpoints %+v", iface)
		}
	})
}

func TestUnsupported(t *testing.T) {
	db := drivedb.New("")
	if got := sat.Unsupported(nil, db); got != "not a USB disk" {
		t.Errorf("nil: %q", got)
	}
	if got := sat.Unsupported(&disk.USB{VendorID: 0x0bda, ProductID: 0x9210}, db); got != "" {
		t.Errorf("Realtek RTL9210 is supported: %q", got)
	}
	if got := sat.Unsupported(&disk.USB{VendorID: 0x174c, ProductID: 0x2362}, db); !strings.Contains(got, "ASMedia ASM2362") {
		t.Errorf("ASMedia: %q", got)
	}
	if got := sat.Unsupported(&disk.USB{VendorID: 0x1058, ProductID: 0x25a3}, db); got != "" {
		t.Errorf("WD Elements: %q", got)
	}
	// A drivedb entry marked as SAT wins over the fallback list.
	db = drivedb.New(`{ "USB: Some SATA box; JMicron", "0x152d:0x0583", "", "", "-d sat" },`)
	if got := sat.Unsupported(&disk.USB{VendorID: 0x152d, ProductID: 0x0583}, db); got != "" {
		t.Errorf("SAT entry: %q", got)
	}
	db = drivedb.New(`{ "USB: ; ", "0x1234:0x5678", "", "", "-d sntjmicron" },`)
	if got := sat.Unsupported(&disk.USB{VendorID: 0x1234, ProductID: 0x5678}, db); !strings.Contains(got, "1234:5678") {
		t.Errorf("unnamed bridge: %q", got)
	}
}

func TestExecBypassesBulkOnly(t *testing.T) {
	var cdbs [][]byte
	dev := &sat.Device{Exec: func(cdb, data []byte, _ time.Duration) error {
		cdbs = append(cdbs, cdb)
		if cdb[14] == ata.CmdSMART {
			return fmt.Errorf("%w (Sense 5/24/00)", sat.ErrCommandFailed)
		}
		for i := range data {
			data[i] = 0xAB
		}
		return nil
	}}
	b, err := dev.ATAIn(sat.TaskFile{Command: ata.CmdIdentify}, 1, time.Second)
	if err != nil || len(b) != 512 || b[0] != 0xAB {
		t.Fatalf("% x %v", b[:4], err)
	}
	// The sense comes with the error: no REQUEST SENSE is sent after it.
	if _, err := dev.SMARTIn(ata.SMARTReadData, 0); !errors.Is(err, sat.ErrCommandFailed) || len(cdbs) != 2 {
		t.Errorf("%v, %d commands", err, len(cdbs))
	}
	if err := dev.Command(nil, nil, time.Second); err == nil || len(cdbs) != 2 {
		t.Error("invalid CDB reached Exec")
	}
}

func FuzzFormatSense(f *testing.F) {
	f.Add(ataStatusSense(0x51, 0x04))
	f.Add([]byte{0x70, 0, 0x00, 0x04, 0x51, 0x40, 0x00, 10, 0, 0, 0, 0, 0x00, 0x1D, 0, 0, 0, 0})
	f.Fuzz(func(_ *testing.T, b []byte) {
		sat.FormatSense(b)
		sat.ATARegisters(b)
	})
}

func TestPassThroughInfo(t *testing.T) {
	fixed := func(key, errReg, status byte) []byte {
		return []byte{0x70, 0, key, errReg, status, 0, 0, 10, 0, 0, 0, 0, 0x00, 0x1D, 0, 0, 0, 0}
	}
	cases := []struct {
		name  string
		sense []byte
		want  bool
	}{
		{"no sense, no ERR", fixed(0, 0, 0x50), true},
		{"recovered error, no ERR", fixed(1, 0, 0x50), true},
		{"descriptor without registers", []byte{0x72, 0x00, 0x00, 0x1D}, true},
		{"ERR bit set", fixed(0, 0x04, 0x51), false},
		{"aborted command", fixed(0xB, 0, 0x50), false},
		{"other ASC", []byte{0x70, 0, 0, 0, 0, 0, 0, 10, 0, 0, 0, 0, 0x24, 0x00}, false},
		{"no sense data", nil, false},
	}
	for _, c := range cases {
		if got := sat.PassThroughInfo(c.sense); got != c.want {
			t.Errorf("%s: sat.PassThroughInfo = %v, want %v", c.name, got, c.want)
		}
	}
}
