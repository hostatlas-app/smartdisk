// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package sattest emulates a USB-SATA bridge (Bulk-Only Transport with ATA
// PASS-THROUGH) in front of a real drive's recorded sectors, with fault
// injection, for tests of everything built on internal/sat.
package sattest

import (
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/sat"
)

// ---- emulated adapter + drive ----------------------------------------------------

// Endpoints of the emulated Bulk-Only interface.
const (
	EpIn         = 0x81
	EpOut        = 0x02
	cbwSignature = 0x43425355
	cswSignature = 0x53425355
)

// Adapter emulates a USB-SATA bridge speaking Bulk-Only Transport with
// ATA PASS-THROUGH (16) in front of a drive whose sectors come from a real
// WD Elements 12 TB (internal/ata/testdata).
type Adapter struct {
	Sectors map[string][]byte // ata.Raw* and devstat keys
	LogDir  []byte            // GPL directory
	// NVMe, when set, makes this a Realtek USB-to-NVMe adapter in front of
	// an SSD with this Identify Controller data and health log.
	NVMe *NVMeDrive

	// pending data-in and CSW of the current command
	dataIn []byte
	csw    []byte
	inData bool

	CDBs      [][]byte
	Tags      []uint32
	SelfTests []byte
	Resets    int
	Clears    []byte
	sense     []byte

	// fault injection
	Reject     func(cdb []byte) bool // CSW status 1
	StallData  bool                  // stall the data phase once
	StallCSW   bool                  // stall the CSW once
	BadTag     bool
	PhaseError bool
	// RejectSense replaces the sense data of a rejected command (default:
	// ILLEGAL REQUEST, INVALID FIELD IN CDB in fixed format).
	RejectSense []byte
	ShortCSW    bool
	ShortData   bool
	OutErr      error // error on the CBW
	InErr       error // error on the data phase
	CSWErr      error // error on the CSW (after a possible stall)
	CtrlErr     error
	Config      []byte
}

//go:embed testdata/wd-elements-12tb.json
var elementsJSON []byte

// ElementsSectors returns the raw sectors of a real WD Elements 12 TB
// (serial number replaced), keyed like smart.Data.Raw.
func ElementsSectors(t testing.TB) map[string][]byte {
	t.Helper()
	var f struct{ Raw map[string]string }
	if err := json.Unmarshal(elementsJSON, &f); err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for k, v := range f.Raw {
		var err error
		if out[k], err = base64.StdEncoding.DecodeString(v); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// New returns an adapter in front of the WD Elements drive. Its GPL log
// directory announces 8 Device Statistics pages.
func New(t testing.TB) *Adapter {
	a := &Adapter{Sectors: ElementsSectors(t), LogDir: make([]byte, 512)}
	binary.LittleEndian.PutUint16(a.LogDir[ata.LogDevStats*2:], 8) // 8 devstat pages
	a.Config = BOTConfig()
	return a
}

// BOTConfig is a configuration descriptor with one BOT interface.
func BOTConfig() []byte {
	return Concat(
		[]byte{9, 2, 32, 0, 1, 1, 0, 0x80, 50}, // configuration
		[]byte{9, 4, 0, 0, 2, 8, 6, 0x50, 0},   // interface 0: mass storage, SCSI, BOT
		[]byte{7, 5, EpIn, 2, 0x00, 0x02, 0},   // bulk IN
		[]byte{7, 5, EpOut, 2, 0x00, 0x02, 0},  // bulk OUT
	)
}

// Concat joins descriptor parts.
func Concat(parts ...[]byte) []byte {
	var out []byte
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func (a *Adapter) Control(reqType, req uint8, val, idx uint16, buf []byte, _ time.Duration) (int, error) {
	if a.CtrlErr != nil {
		return 0, a.CtrlErr
	}
	switch {
	case reqType == 0x80 && req == 6 && val == 0x0200:
		return copy(buf, a.Config), nil
	case reqType == 0x21 && req == 0xFF:
		a.Resets++
		a.dataIn, a.csw, a.inData = nil, nil, false
		return 0, nil
	}
	return 0, fmt.Errorf("unexpected control request %02x/%02x", reqType, req)
}

func (a *Adapter) ClearHalt(ep byte) error {
	a.Clears = append(a.Clears, ep)
	return nil
}

func (a *Adapter) Bulk(ep byte, buf []byte, _ time.Duration) (int, error) {
	if ep == EpOut {
		if a.OutErr != nil {
			return 0, a.OutErr
		}
		return a.handleCBW(buf)
	}
	if ep != EpIn {
		return 0, fmt.Errorf("bulk on unknown endpoint %02x", ep)
	}
	if a.inData {
		a.inData = false
		if a.InErr != nil {
			return 0, a.InErr
		}
		if a.StallData {
			a.StallData = false
			return 0, fmt.Errorf("data: %w", sat.ErrStall)
		}
		if a.ShortData {
			return copy(buf[:100], a.dataIn), nil
		}
		return copy(buf, a.dataIn), nil
	}
	if a.StallCSW {
		a.StallCSW = false
		return 0, fmt.Errorf("csw: %w", sat.ErrStall)
	}
	if a.CSWErr != nil {
		return 0, a.CSWErr
	}
	if a.csw == nil {
		return 0, errors.New("no CSW pending")
	}
	n := copy(buf, a.csw)
	if a.ShortCSW {
		n = 12
	}
	a.csw = nil
	return n, nil
}

func (a *Adapter) handleCBW(cbw []byte) (int, error) {
	if len(cbw) != 31 || binary.LittleEndian.Uint32(cbw) != cbwSignature {
		return 0, errors.New("bad CBW")
	}
	tag := binary.LittleEndian.Uint32(cbw[4:])
	a.Tags = append(a.Tags, tag)
	length := binary.LittleEndian.Uint32(cbw[8:])
	cdb := append([]byte(nil), cbw[15:15+cbw[14]]...)
	a.CDBs = append(a.CDBs, cdb)

	status := byte(0)
	data, err := a.execute(cdb)
	if err != nil || (a.Reject != nil && a.Reject(cdb)) {
		status, data = 1, nil
		a.sense = []byte{0x70, 0, 0x05, 0, 0, 0, 0, 10, 0, 0, 0, 0, 0x24, 0x00, 0, 0, 0, 0} // ILLEGAL REQUEST, INVALID FIELD IN CDB
		if a.RejectSense != nil {
			a.sense = a.RejectSense
		}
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
	if a.BadTag {
		tag++
	}
	binary.LittleEndian.PutUint32(a.csw[4:], tag)
	a.csw[12] = status
	if a.PhaseError {
		a.csw[12] = 2
	}
	return len(cbw), nil
}

var errUnsupported = errors.New("unsupported")

func (a *Adapter) execute(cdb []byte) ([]byte, error) {
	if cdb[0] == 0x03 { // REQUEST SENSE
		s := a.sense
		a.sense = nil
		return s, nil
	}
	if a.NVMe != nil {
		return a.NVMe.execute(cdb)
	}
	if cdb[0] != 0x85 {
		return nil, errUnsupported
	}
	cmd, feat, lbaLow := cdb[14], cdb[4], cdb[8]
	switch {
	case cmd == ata.CmdIdentify:
		return a.Sectors[ata.RawIdentify], nil
	case cmd == ata.CmdSMART && (cdb[10] != ata.SMARTLBAMid || cdb[12] != ata.SMARTLBAHigh):
		return nil, errUnsupported
	case cmd == ata.CmdSMART && feat == ata.SMARTReadData:
		return a.Sectors[ata.RawSmartData], nil
	case cmd == ata.CmdSMART && feat == ata.SMARTReadThresholds:
		return a.Sectors[ata.RawThresholds], nil
	case cmd == ata.CmdSMART && feat == ata.SMARTReadLog && lbaLow == ata.LogSelfTest:
		return a.Sectors[ata.RawSelfTestLog], nil
	case cmd == ata.CmdSMART && feat == ata.SMARTReadLog && lbaLow == ata.LogErrorSummary:
		return a.Sectors[ata.RawErrorLog], nil
	case cmd == ata.CmdSMART && feat == ata.SMARTExecOffline:
		if cdb[1] != 3<<1 {
			return nil, errUnsupported
		}
		a.SelfTests = append(a.SelfTests, lbaLow)
		return nil, nil
	case cmd == ata.CmdReadLogExt:
		if cdb[1] != 4<<1|1 {
			return nil, errUnsupported
		}
		page := int(cdb[9])<<8 | int(cdb[10])
		switch lbaLow {
		case ata.LogDirectory:
			return a.LogDir, nil
		case ata.LogDevStats:
			if b, ok := a.Sectors[ata.DevStatKey(page)]; ok {
				return b, nil
			}
		case ata.LogExtError:
			count := int(cdb[5])<<8 | int(cdb[6])
			if b, ok := a.Sectors[ata.RawExtErrorLog]; ok && page == 0 {
				return b[:min(len(b), count*ata.SectorSize)], nil
			}
		}
	}
	return nil, errUnsupported
}

// Device returns a SAT device on the emulated interface.
func (a *Adapter) Device() *sat.Device {
	return &sat.Device{T: a, Iface: sat.Interface{Number: 0, In: EpIn, Out: EpOut}}
}

// NVMeDrive is the SSD behind an emulated Realtek USB-to-NVMe adapter.
type NVMeDrive struct {
	Identify, Health []byte
}

// NewNVMe returns a Realtek adapter in front of an SSD.
func NewNVMe(identify, health []byte) *Adapter {
	return &Adapter{NVMe: &NVMeDrive{Identify: identify, Health: health}, Config: BOTConfig()}
}

// execute answers Realtek's NVMe pass-through like the RTL9210: Identify
// Controller and the health log, nothing else and no ATA.
func (n *NVMeDrive) execute(cdb []byte) ([]byte, error) {
	if cdb[0] != sat.RealtekPassThrough {
		return nil, errUnsupported
	}
	size := int(binary.LittleEndian.Uint16(cdb[1:]))
	switch {
	case cdb[3] == sat.NVMeIdentify && cdb[4] == 1 && size == len(n.Identify):
		return n.Identify, nil
	case cdb[3] == sat.NVMeGetLogPage && cdb[4] == 2 && size <= 512:
		return n.Health[:size], nil
	}
	return nil, errUnsupported
}

// NVMeBuffers are the Identify Controller data and health log of a test
// SSD: 1 TB, 45 °C, 2 % used, 1234 hours, no media errors.
func NVMeBuffers() (identify, health []byte) {
	identify, health = make([]byte, 4096), make([]byte, 512)
	copy(identify[4:], "TESTNVME0001        ")
	copy(identify[24:], "TEST NVME SSD 1TB                       ")
	copy(identify[64:], "1B2QEXM7")
	binary.LittleEndian.PutUint64(identify[280:], 1000204886016)
	binary.LittleEndian.PutUint16(health[1:], 273+45)
	health[3], health[4], health[5] = 100, 10, 2
	binary.LittleEndian.PutUint64(health[112:], 321)
	binary.LittleEndian.PutUint64(health[128:], 1234)
	return identify, health
}
