// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package sat reads SMART data from USB disks without a kernel extension.
//
// It speaks USB Bulk-Only Transport (BOT) itself and wraps ATA commands in
// SCSI "ATA PASS-THROUGH (16)" (SAT, opcode 0x85). The USB access itself is
// behind the Transport interface (libusb on macOS), so the protocol logic is
// tested against an emulated adapter.
//
// Only read commands are sent – IDENTIFY DEVICE, SMART READ DATA/THRESHOLDS/
// LOG and READ LOG EXT – plus SMART EXECUTE OFF-LINE IMMEDIATE for self-tests.
package sat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// Transport is the USB access a SAT device needs.
type Transport interface {
	// Bulk transfers buf to (OUT) or from (IN, ep&0x80) the endpoint and
	// returns the number of bytes transferred. A stalled endpoint must be
	// reported as an error wrapping ErrStall.
	Bulk(ep byte, buf []byte, timeout time.Duration) (int, error)
	Control(reqType, req uint8, val, idx uint16, buf []byte, timeout time.Duration) (int, error)
	ClearHalt(ep byte) error
}

var (
	// ErrStall is a stalled endpoint (libusb's LIBUSB_ERROR_PIPE).
	ErrStall = errors.New("usb: endpoint stalled")
	// ErrCommandFailed means the adapter or drive rejected the command
	// (CSW status 1); details are in the sense data.
	ErrCommandFailed = errors.New("command rejected by the drive/adapter")
	// ErrShortData means the adapter reported success but sent less data
	// than requested.
	ErrShortData = errors.New("adapter returned less data than requested")
	// ErrUASOnly means the adapter offers UAS but no Bulk-Only interface.
	ErrUASOnly = errors.New("adapter only supports UAS, not Bulk-Only – not supported yet")
	// ErrNoBOT means there is no mass-storage Bulk-Only interface at all.
	ErrNoBOT = errors.New("no USB mass-storage (Bulk-Only) interface found")
)

// Timeouts. The first command may have to wait for the disk to spin up.
const (
	cbwTimeout      = 5 * time.Second
	SpinUpTimeout   = 30 * time.Second
	CommandTimeout  = 10 * time.Second
	NonDataTimeout  = 15 * time.Second
	controlTimeout  = 5 * time.Second
	DescriptorLimit = 512
)

// Interface is a Bulk-Only mass-storage interface and its two endpoints.
// UAS is set when the interface also offers UAS in another alternate
// setting – the one macOS uses then.
type Interface struct {
	Number  int
	In, Out byte
	UAS     bool
}

// FindBOTInterface parses a configuration descriptor for a USB mass-storage
// Bulk-Only interface (class 8, subclass 6 SCSI, protocol 0x50) with a bulk
// IN and a bulk OUT endpoint. Alternate settings other than 0 are ignored.
func FindBOTInterface(cfg []byte) (Interface, error) {
	cur, sawUAS := -1, false
	var in, out byte
	var found *Interface
	uasOn := map[int]bool{} // interfaces with a UAS alternate setting
	for i := 0; i+1 < len(cfg) && cfg[i] >= 2; i += int(cfg[i]) {
		l, typ := int(cfg[i]), cfg[i+1]
		if i+l > len(cfg) {
			break
		}
		d := cfg[i : i+l]
		switch typ {
		case 4: // INTERFACE
			if cur >= 0 && in != 0 && out != 0 && found == nil {
				found = &Interface{Number: cur, In: in, Out: out}
			}
			cur, in, out = -1, 0, 0
			if l < 9 || d[5] != 8 || d[6] != 6 {
				continue
			}
			switch {
			case d[7] == 0x50 && d[3] == 0:
				cur = int(d[2])
			case d[7] == 0x62:
				sawUAS = true
				uasOn[int(d[2])] = true
			}
		case 5: // ENDPOINT
			if cur < 0 || l < 7 || d[3]&3 != 2 { // bulk only
				continue
			}
			if d[2]&0x80 != 0 {
				in = d[2]
			} else {
				out = d[2]
			}
		}
	}
	if cur >= 0 && in != 0 && out != 0 && found == nil {
		found = &Interface{Number: cur, In: in, Out: out}
	}
	if found != nil {
		found.UAS = uasOn[found.Number]
		return *found, nil
	}
	if sawUAS {
		return Interface{}, ErrUASOnly
	}
	return Interface{}, ErrNoBOT
}

// MaxTransfer bounds one data phase (65535 log sectors, the READ LOG EXT maximum).
const MaxTransfer = 0xFFFF * ata.SectorSize

// Device is a SAT device on a claimed Bulk-Only interface, or one the
// operating system passes SCSI commands to (Exec).
type Device struct {
	T     Transport
	Iface Interface
	// Exec runs a command through the operating system instead of over
	// USB Bulk-Only (Linux SG_IO). Its errors already carry the sense data.
	Exec func(cdb, data []byte, timeout time.Duration) error
	tag  uint32
}

const (
	cbwSignature = 0x43425355 // "USBC"
	cswSignature = 0x53425355 // "USBS"
	cswLen       = 13
)

// ResetRecovery is the Bulk-Only reset recovery: mass storage reset, then
// clear both endpoints.
func (d *Device) ResetRecovery() {
	_, _ = d.T.Control(0x21, 0xFF, 0, uint16(d.Iface.Number), nil, controlTimeout) //nolint:gosec // G115: interface numbers are 8-bit descriptor fields
	_ = d.T.ClearHalt(d.Iface.In)
	_ = d.T.ClearHalt(d.Iface.Out)
}

// Command runs one SCSI command (data-in, or no data when data is empty).
func (d *Device) Command(cdb, data []byte, timeout time.Duration) error {
	if len(cdb) == 0 || len(cdb) > 16 {
		return fmt.Errorf("sat: invalid CDB length %d", len(cdb))
	}
	if len(data) > MaxTransfer {
		return fmt.Errorf("sat: transfer of %d bytes exceeds %d", len(data), MaxTransfer)
	}
	if d.Exec != nil {
		return d.Exec(cdb, data, timeout)
	}
	d.tag++
	cbw := make([]byte, 31)
	binary.LittleEndian.PutUint32(cbw[0:], cbwSignature)
	binary.LittleEndian.PutUint32(cbw[4:], d.tag)
	binary.LittleEndian.PutUint32(cbw[8:], uint32(len(data))) //nolint:gosec // G115: len(data) ≤ MaxTransfer
	if len(data) > 0 {
		cbw[12] = 0x80 // data-in
	}
	cbw[14] = byte(len(cdb)) //nolint:gosec // G115: checked ≤ 16 above
	copy(cbw[15:], cdb)

	if _, err := d.T.Bulk(d.Iface.Out, cbw, cbwTimeout); err != nil {
		d.ResetRecovery()
		return err
	}
	got := 0
	if len(data) > 0 {
		n, err := d.T.Bulk(d.Iface.In, data, timeout)
		if err != nil {
			if !errors.Is(err, ErrStall) {
				d.ResetRecovery()
				return err
			}
			_ = d.T.ClearHalt(d.Iface.In) // the CSW still follows
		}
		got = n
	}
	csw := make([]byte, cswLen)
	n, err := d.T.Bulk(d.Iface.In, csw, timeout)
	if errors.Is(err, ErrStall) {
		_ = d.T.ClearHalt(d.Iface.In)
		n, err = d.T.Bulk(d.Iface.In, csw, timeout)
	}
	if err != nil {
		d.ResetRecovery()
		return err
	}
	if n != cswLen || binary.LittleEndian.Uint32(csw[0:]) != cswSignature || binary.LittleEndian.Uint32(csw[4:]) != d.tag {
		d.ResetRecovery()
		return errors.New("invalid response from the USB adapter (CSW)")
	}
	switch csw[12] {
	case 0:
		// A "passed" command that delivered less data than requested would
		// leave zeros in the buffer that look like real values.
		if got < len(data) {
			return fmt.Errorf("%w: %d of %d bytes", ErrShortData, got, len(data))
		}
		return nil
	case 1:
		return ErrCommandFailed
	default:
		d.ResetRecovery()
		return errors.New("USB protocol phase error")
	}
}

// senseLen is the REQUEST SENSE allocation: room for descriptor sense data
// with an ATA Status Return descriptor (8 + 14 bytes).
const senseLen = 32

// Sense fetches REQUEST SENSE after a failed command ("" if unavailable).
func (d *Device) Sense() string {
	buf := make([]byte, senseLen)
	// Most adapters send 18 bytes of fixed-format sense data: less than
	// asked for is normal here, the unsent rest stays zero.
	if err := d.Command([]byte{0x03, 0, 0, 0, senseLen, 0}, buf, controlTimeout); err != nil && !errors.Is(err, ErrShortData) {
		return ""
	}
	return FormatSense(buf)
}

// FormatSense renders sense key / ASC / ASCQ of fixed or descriptor sense
// data, followed by the drive's ATA status and error registers when the
// adapter passed them on (SAT: ATA Status Return descriptor, or fixed
// format with ASC/ASCQ 00/1D).
func FormatSense(b []byte) string {
	key, asc, ascq, ok := SenseCodes(b)
	if !ok {
		return ""
	}
	s := fmt.Sprintf("Sense %X/%02X/%02X", key, asc, ascq)
	if status, errReg, ok := ATARegisters(b); ok {
		s += ", " + describeATA(status, errReg)
	}
	return s
}

// SenseCodes returns sense key, ASC and ASCQ of fixed or descriptor sense
// data.
func SenseCodes(b []byte) (key, asc, ascq byte, ok bool) {
	if len(b) < 4 {
		return 0, 0, 0, false
	}
	switch b[0] & 0x7f {
	case 0x72, 0x73: // descriptor format
		return b[1] & 0xf, b[2], b[3], true
	case 0x70, 0x71: // fixed format
		if len(b) >= 14 {
			return b[2] & 0xf, b[12], b[13], true
		}
	}
	return 0, 0, 0, false
}

// PassThroughInfo reports the "ATA pass-through information available"
// sense (key NO SENSE or RECOVERED ERROR, 00/1D) of a command that worked:
// some bridges send it every time. With the drive's registers attached and
// their ERR bit set, the command failed after all.
func PassThroughInfo(b []byte) bool {
	key, asc, ascq, ok := SenseCodes(b)
	if !ok || key > 1 || asc != 0 || ascq != 0x1d {
		return false
	}
	status, _, regs := ATARegisters(b)
	return !regs || status&0x01 == 0
}

// ATARegisters extracts the drive's ATA status and error registers from
// sense data: the ATA Status Return descriptor (code 09h) of descriptor
// format, or the INFORMATION field of fixed format with ASC/ASCQ 00/1D
// "ATA pass-through information available" (SAT-3).
func ATARegisters(b []byte) (status, errReg byte, ok bool) {
	if len(b) < 8 {
		return 0, 0, false
	}
	switch b[0] & 0x7f {
	case 0x72, 0x73:
		end := min(8+int(b[7]), len(b))
		for i := 8; i+1 < end; i += 2 + int(b[i+1]) {
			if b[i] == 0x09 && b[i+1] >= 0x0c && i+13 < end {
				return b[i+13], b[i+3], true
			}
		}
	case 0x70, 0x71:
		if len(b) >= 14 && b[12] == 0x00 && b[13] == 0x1d {
			return b[4], b[3], true
		}
	}
	return 0, 0, false
}

// describeATA words the registers: "ATA status 51 error 04: command
// aborted (ABRT)". The error register only counts when the status
// register's ERR bit is set.
func describeATA(status, errReg byte) string {
	s := fmt.Sprintf("ATA status %02X error %02X", status, errReg)
	if status&0x01 == 0 {
		return s + ": no error bit set"
	}
	switch kind := (smart.ErrorRegisters{Error: int(errReg)}).Kind(); {
	case errReg == 0x04:
		return s + ": command aborted (ABRT)"
	case kind != "":
		return s + ": " + kind
	}
	return s
}

// withSense adds the sense data to a rejected command.
func (d *Device) withSense(err error) error {
	if errors.Is(err, ErrCommandFailed) && d.Exec == nil {
		if s := d.Sense(); s != "" {
			return fmt.Errorf("%w (%s)", err, s)
		}
	}
	return err
}

// TaskFile is the ATA register set of a 28-bit command.
type TaskFile struct {
	Command, Features, LBALow, LBAMid, LBAHigh byte
}

// PassThroughIn builds the ATA PASS-THROUGH (16) CDB for a PIO data-in
// command transferring sectors×512 bytes.
func PassThroughIn(tf TaskFile, sectors int) []byte {
	cdb := make([]byte, 16)
	cdb[0] = 0x85   // ATA PASS-THROUGH (16)
	cdb[1] = 4 << 1 // protocol 4 = PIO data-in
	cdb[2] = 0x0E   // T_DIR=in, BYT_BLOK=1, T_LENGTH=sector count field
	cdb[4] = tf.Features
	cdb[6] = byte(sectors) //nolint:gosec // G115: callers check 1..255 (ATAIn)
	cdb[8] = tf.LBALow
	cdb[10] = tf.LBAMid
	cdb[12] = tf.LBAHigh
	cdb[14] = tf.Command
	return cdb
}

// PassThroughNonData builds the CDB for an ATA command without data.
func PassThroughNonData(tf TaskFile) []byte {
	cdb := make([]byte, 16)
	cdb[0] = 0x85
	cdb[1] = 3 << 1 // protocol 3 = non-data
	cdb[4] = tf.Features
	cdb[8] = tf.LBALow
	cdb[10] = tf.LBAMid
	cdb[12] = tf.LBAHigh
	cdb[14] = tf.Command
	return cdb
}

// PassThroughReadLogExt builds the CDB for READ LOG EXT (48-bit, PIO data-in).
func PassThroughReadLogExt(addr byte, page uint16, count int) []byte {
	cdb := make([]byte, 16)
	cdb[0] = 0x85
	cdb[1] = 4<<1 | 1 // PIO data-in, EXTEND (48-bit)
	cdb[2] = 0x0E
	cdb[5] = byte(count >> 8) //nolint:gosec // G115: 16-bit count split into two bytes (ReadLogExt checks ≤ 0xFFFF)
	cdb[6] = byte(count)      //nolint:gosec // G115: low byte of the 16-bit count
	cdb[8] = addr             // LBA 7:0   – log address
	cdb[9] = byte(page >> 8)  //nolint:gosec // G115: LBA 39:32 – page number 15:8
	cdb[10] = byte(page)      //nolint:gosec // G115: LBA 15:8 – page number 7:0
	cdb[14] = ata.CmdReadLogExt
	return cdb
}

// ATAIn sends a PIO data-in ATA command and returns the sectors read.
func (d *Device) ATAIn(tf TaskFile, sectors int, timeout time.Duration) ([]byte, error) {
	if sectors < 1 || sectors > 255 {
		return nil, fmt.Errorf("sat: invalid sector count %d", sectors)
	}
	data := make([]byte, ata.SectorSize*sectors)
	if err := d.Command(PassThroughIn(tf, sectors), data, timeout); err != nil {
		return nil, d.withSense(err)
	}
	return data, nil
}

// ATANonData sends an ATA command without data transfer.
func (d *Device) ATANonData(tf TaskFile) error {
	return d.withSense(d.Command(PassThroughNonData(tf), nil, NonDataTimeout))
}

// SMARTIn runs a SMART data-in subcommand (READ DATA, THRESHOLDS, READ LOG).
func (d *Device) SMARTIn(feature, lbaLow byte) ([]byte, error) {
	return d.ATAIn(TaskFile{ata.CmdSMART, feature, lbaLow, ata.SMARTLBAMid, ata.SMARTLBAHigh}, 1, CommandTimeout)
}

// ReadLogExt reads count sectors of a General Purpose log page.
func (d *Device) ReadLogExt(addr byte, page uint16, count int) ([]byte, error) {
	if count < 1 || count > 0xFFFF {
		return nil, fmt.Errorf("sat: invalid sector count %d", count)
	}
	data := make([]byte, ata.SectorSize*count)
	if err := d.Command(PassThroughReadLogExt(addr, page, count), data, CommandTimeout); err != nil {
		return nil, err
	}
	return data, nil
}

// StartSelfTest runs SMART EXECUTE OFF-LINE IMMEDIATE with the given
// subcommand (ata.SelfTestShort, SelfTestExtended or SelfTestAbort).
func (d *Device) StartSelfTest(sub byte) error {
	return d.ATANonData(TaskFile{ata.CmdSMART, ata.SMARTExecOffline, sub, ata.SMARTLBAMid, ata.SMARTLBAHigh})
}

// ReadSectors reads identify data, SMART data, thresholds, the self-test and
// error logs and the extra cross-check logs. Optional parts that fail are
// left nil. On an error after IDENTIFY the sectors read so far are returned
// with the error, so the caller can still show the drive's identity.
func (d *Device) ReadSectors(db *drivedb.DB, logf func(string, ...any)) (ata.Sectors, error) {
	var s ata.Sectors
	logf("Reading identify data …")
	idb, err := d.ATAIn(TaskFile{Command: ata.CmdIdentify}, 1, SpinUpTimeout)
	if err != nil {
		return s, fmt.Errorf("IDENTIFY failed – the adapter probably does not support ATA PASS-THROUGH: %w", err)
	}
	id, err := ata.ParseIdentify(idb)
	if err != nil {
		return s, fmt.Errorf("identify data: %w", err)
	}
	s.Identify = idb
	if !id.SmartSupported {
		return s, errors.New("drive does not support SMART")
	}
	if !id.SmartEnabled {
		return s, errors.New("SMART is disabled on the drive")
	}

	logf("Reading SMART data …")
	data, err := d.SMARTIn(ata.SMARTReadData, 0)
	if err != nil {
		return s, fmt.Errorf("SMART READ DATA: %w", err)
	}
	if !ata.ChecksumOK(data) {
		return s, errors.New("SMART data corrupt (checksum)")
	}
	s.SmartData = data
	if b, err := d.SMARTIn(ata.SMARTReadThresholds, 0); err == nil && ata.ChecksumOK(b) {
		s.Thresholds = b
	}
	if b, err := d.SMARTIn(ata.SMARTReadLog, ata.LogSelfTest); err == nil {
		s.SelfTestLog = b
	} else {
		s.Fail(ata.RawSelfTestLog, err.Error())
	}
	if b, err := d.SMARTIn(ata.SMARTReadLog, ata.LogErrorSummary); err == nil {
		s.ErrorLog = b
	} else {
		s.Fail(ata.RawErrorLog, err.Error())
	}

	logf("Reading device statistics …")
	s.Logs = map[string][]byte{}
	if s.Failed == nil {
		s.Failed = map[string]string{}
	}
	ata.CollectExtraLogs(d.ReadLogExt, id.Model, db.Lookup(id.Model, id.Firmware).Family, s.Logs, s.Failed)
	if len(s.Failed) == 0 {
		s.Failed = nil
	}
	return s, nil
}

// Unsupported explains why SMART over USB cannot work for a USB disk, or
// "": SAT bridges and Realtek's USB-to-NVMe adapters are supported.
func Unsupported(u *disk.USB, db *drivedb.DB) string {
	if u == nil {
		return "not a USB disk"
	}
	if b, ok := db.LookupUSB(u.VendorID, u.ProductID); ok && b.NVMe() && !b.Realtek() {
		name := b.Name
		if name == "" {
			name = fmt.Sprintf("%04x:%04x", u.VendorID, u.ProductID)
		}
		return "USB-to-NVMe adapter (" + name + ") – SMART over USB is not supported for these yet"
	}
	return ""
}
