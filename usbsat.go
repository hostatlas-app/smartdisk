// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

// SMART over USB without a kernel extension:
//   1. unmount the disk and detach Apple's mass-storage driver (root, libusb),
//   2. speak USB Bulk-Only Transport (BOT) ourselves,
//   3. wrap ATA commands in SCSI "ATA PASS-THROUGH (16)" (SAT, opcode 0x85),
//   4. hand the interface back so macOS re-attaches and remounts the disk.
// Only read commands are sent: IDENTIFY DEVICE, SMART READ DATA,
// SMART READ THRESHOLDS and SMART READ LOG.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

type satDev struct {
	h           *usbHandle
	iface       int
	in, out     byte
	tag         uint32
	interrupted <-chan os.Signal // Ctrl-C while the driver is detached
}

var errCmdFailed = errors.New("command rejected by the drive/adapter")

// findBOTInterface parses the configuration descriptor for a USB mass-storage
// Bulk-Only interface (class 8, subclass 6, protocol 0x50).
func findBOTInterface(cfg []byte) (iface int, in, out byte, uasOnly bool, err error) {
	iface = -1
	cur, curProto := -1, 0
	sawUAS := false
	for i := 0; i+1 < len(cfg) && cfg[i] >= 2; i += int(cfg[i]) {
		l, typ := int(cfg[i]), cfg[i+1]
		if i+l > len(cfg) {
			break
		}
		d := cfg[i : i+l]
		switch typ {
		case 4: // interface
			if l < 9 {
				continue
			}
			cur, curProto = -1, int(d[7])
			if d[5] == 8 && d[6] == 6 {
				if d[7] == 0x50 && d[3] == 0 && iface < 0 {
					cur = int(d[2])
				} else if d[7] == 0x62 {
					sawUAS = true
				}
			}
		case 5: // endpoint
			if cur < 0 || l < 7 || d[3]&3 != 2 || curProto != 0x50 {
				continue
			}
			if d[2]&0x80 != 0 {
				in = d[2]
			} else {
				out = d[2]
			}
			if in != 0 && out != 0 && iface < 0 {
				iface = cur
			}
		}
	}
	if iface < 0 {
		if sawUAS {
			return -1, 0, 0, true, errors.New("adapter only supports UAS, not Bulk-Only – not supported yet")
		}
		return -1, 0, 0, false, errors.New("no USB mass-storage (Bulk-Only) interface found")
	}
	return iface, in, out, false, nil
}

func (s *satDev) resetRecovery() {
	s.h.control(0x21, 0xFF, 0, uint16(s.iface), nil, 5000) // Bulk-Only Mass Storage Reset
	s.h.clearHalt(s.in)
	s.h.clearHalt(s.out)
}

// command runs one SCSI command via Bulk-Only Transport (data-in or none).
func (s *satDev) command(cdb, data []byte, timeoutMs uint) error {
	s.tag++
	cbw := make([]byte, 31)
	binary.LittleEndian.PutUint32(cbw[0:], 0x43425355) // "USBC"
	binary.LittleEndian.PutUint32(cbw[4:], s.tag)
	binary.LittleEndian.PutUint32(cbw[8:], uint32(len(data)))
	if len(data) > 0 {
		cbw[12] = 0x80 // data-in
	}
	cbw[14] = byte(len(cdb))
	copy(cbw[15:], cdb)

	if _, err := s.h.bulk(s.out, cbw, 5000); err != nil {
		s.resetRecovery()
		return err
	}
	if len(data) > 0 {
		if _, err := s.h.bulk(s.in, data, timeoutMs); err != nil {
			if !isPipe(err) {
				s.resetRecovery()
				return err
			}
			s.h.clearHalt(s.in)
		}
	}
	csw := make([]byte, 13)
	_, err := s.h.bulk(s.in, csw, timeoutMs)
	if isPipe(err) {
		s.h.clearHalt(s.in)
		_, err = s.h.bulk(s.in, csw, timeoutMs)
	}
	if err != nil {
		s.resetRecovery()
		return err
	}
	if binary.LittleEndian.Uint32(csw[0:]) != 0x53425355 || binary.LittleEndian.Uint32(csw[4:]) != s.tag {
		s.resetRecovery()
		return errors.New("invalid response from the USB adapter (CSW)")
	}
	switch csw[12] {
	case 0:
		return nil
	case 1:
		return errCmdFailed
	default:
		s.resetRecovery()
		return errors.New("USB protocol phase error")
	}
}

// senseString fetches REQUEST SENSE after a failed command, for diagnostics.
func (s *satDev) senseString() string {
	buf := make([]byte, 18)
	if err := s.command([]byte{0x03, 0, 0, 0, 18, 0}, buf, 5000); err != nil {
		return ""
	}
	if buf[0]&0x7f == 0x72 || buf[0]&0x7f == 0x73 { // descriptor format
		return fmt.Sprintf("Sense %X/%02X/%02X", buf[1]&0xf, buf[2], buf[3])
	}
	return fmt.Sprintf("Sense %X/%02X/%02X", buf[2]&0xf, buf[12], buf[13])
}

// ataIn sends an ATA PIO data-in command wrapped in ATA PASS-THROUGH (16).
func (s *satDev) ataIn(cmd, features, lbaLow, lbaMid, lbaHigh byte, sectors int, timeoutMs uint) ([]byte, error) {
	data := make([]byte, 512*sectors)
	cdb := make([]byte, 16)
	cdb[0] = 0x85     // ATA PASS-THROUGH (16)
	cdb[1] = 4 << 1   // protocol 4 = PIO data-in
	cdb[2] = 0x0E     // T_DIR=in, BYT_BLOK=1, T_LENGTH=sector count field
	cdb[4] = features // FEATURES (7:0)
	cdb[6] = byte(sectors)
	cdb[8] = lbaLow
	cdb[10] = lbaMid
	cdb[12] = lbaHigh
	cdb[14] = cmd
	if err := s.command(cdb, data, timeoutMs); err != nil {
		if errors.Is(err, errCmdFailed) {
			if sense := s.senseString(); sense != "" {
				return nil, fmt.Errorf("%w (%s)", err, sense)
			}
		}
		return nil, err
	}
	return data, nil
}

func (s *satDev) smartIn(feature, lbaLow byte) ([]byte, error) {
	return s.ataIn(0xB0, feature, lbaLow, 0x4F, 0xC2, 1, 10000)
}

func checksumOK(b []byte) bool {
	var sum byte
	for _, c := range b {
		sum += c
	}
	return sum == 0
}

// usbSMARTRaw holds the sectors read from the drive.
type usbSMARTRaw struct {
	identify, data, thresh, selftest, errlog []byte
	logs                                     map[string][]byte // extra logs (Device Statistics, FARM)
}

// nvmeBridges are USB-to-NVMe adapters. They need vendor-specific commands
// instead of ATA PASS-THROUGH, so the SAT path cannot work with them.
var nvmeBridges = map[[2]int64]string{
	{0x0bda, 0x9210}: "Realtek RTL9210", {0x0bda, 0x9220}: "Realtek RTL9220", {0x0bda, 0x9221}: "Realtek RTL9221",
	{0x152d, 0x0583}: "JMicron JMS583", {0x152d, 0x0562}: "JMicron JMS562", {0x152d, 0x0567}: "JMicron JMS567",
	{0x174c, 0x2362}: "ASMedia ASM2362", {0x174c, 0x2364}: "ASMedia ASM2364",
}

// usbSMARTUnsupported explains why a USB disk cannot be read over SAT, or "".
func usbSMARTUnsupported(d *Disk) string {
	if d.USB == nil {
		return "not a USB disk"
	}
	if name, ok := nvmeBridges[[2]int64{d.USB.VendorID, d.USB.ProductID}]; ok {
		return "USB-to-NVMe adapter (" + name + ") – SMART over USB is not supported for these yet"
	}
	return ""
}

// readUSBSMART performs the whole detach → query → re-attach cycle.
func readUSBSMART(d *Disk, logf func(string, ...any)) (*usbSMARTRaw, error) {
	var raw *usbSMARTRaw
	err := withUSBSession(d, logf, func(s *satDev) error {
		var err error
		raw, err = s.readAll(logf)
		return err
	})
	return raw, err
}

// withUSBSession ejects the disk, detaches the macOS driver, runs fn with a
// SAT device and always hands the disk back to macOS afterwards.
func withUSBSession(d *Disk, logf func(string, ...any), fn func(s *satDev) error) error {
	if why := usbSMARTUnsupported(d); why != "" {
		return errors.New(why)
	}
	if os.Geteuid() != 0 {
		return errors.New("needs root privileges (sudo) to briefly detach the macOS driver")
	}
	ctx, err := newUSBContext()
	if err != nil {
		return err
	}
	defer ctx.close()

	h, err := ctx.openBySerial(uint16(d.USB.VendorID), uint16(d.USB.ProductID), d.USB.Serial)
	if err != nil {
		return err
	}
	defer h.close()

	cfg := make([]byte, 512)
	n, err := h.control(0x80, 6, 0x0200, 0, cfg, 2000) // GET_DESCRIPTOR(CONFIGURATION 0)
	if err != nil {
		return err
	}
	iface, in, out, _, err := findBOTInterface(cfg[:n])
	if err != nil {
		return err
	}

	logf("Ejecting %s …", d.ID)
	if outp, err := exec.Command("diskutil", "unmountDisk", d.ID).CombinedOutput(); err != nil {
		return fmt.Errorf("eject failed (is the disk in use?): %s", strings.TrimSpace(string(outp)))
	}

	// From here on the macOS driver is detached: never leave without
	// handing the device back, even on Ctrl-C.
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)

	logf("Detaching the macOS driver …")
	if err := h.detach(iface); err != nil {
		exec.Command("diskutil", "mountDisk", d.ID).Run()
		return fmt.Errorf("cannot detach the driver: %w", err)
	}
	defer func() {
		logf("Handing the disk back to macOS …")
		h.release(iface)
		if err := h.attach(iface); err != nil {
			logf("Note: re-attaching the driver reported %v – re-plug the disk if it does not reappear", err)
		}
	}()
	if err := h.claim(iface); err != nil {
		return err
	}
	return fn(&satDev{h: h, iface: iface, in: in, out: out, interrupted: sigs})
}

// readAll reads identify data, SMART data, thresholds, logs and the extra
// cross-check logs.
func (s *satDev) readAll(logf func(string, ...any)) (*usbSMARTRaw, error) {
	raw := &usbSMARTRaw{}
	var err error
	logf("Reading identify data …")
	// The first command may have to wait for the disk to spin up.
	if raw.identify, err = s.ataIn(0xEC, 0, 0, 0, 0, 1, 30000); err != nil {
		return nil, fmt.Errorf("IDENTIFY failed – the adapter probably does not support ATA PASS-THROUGH: %w", err)
	}
	if raw.identify[510] == 0xA5 && !checksumOK(raw.identify) {
		return nil, errors.New("identify data corrupt (checksum)")
	}
	id := parseIdentify(raw.identify)
	if !id.SmartSupported {
		return raw, errors.New("drive does not support SMART")
	}
	if !id.SmartEnabled {
		return raw, errors.New("SMART is disabled on the drive")
	}

	logf("Reading SMART data …")
	if raw.data, err = s.smartIn(0xD0, 0); err != nil {
		return raw, fmt.Errorf("SMART READ DATA: %w", err)
	}
	if !checksumOK(raw.data) {
		return raw, errors.New("SMART data corrupt (checksum)")
	}
	if raw.thresh, err = s.smartIn(0xD1, 0); err != nil || !checksumOK(raw.thresh) {
		raw.thresh = nil // thresholds are optional for the report
	}
	if raw.selftest, err = s.smartIn(0xD5, 0x06); err != nil {
		raw.selftest = nil
	}
	if raw.errlog, err = s.smartIn(0xD5, 0x01); err != nil {
		raw.errlog = nil
	}
	logf("Reading device statistics …")
	_, family, _ := loadDriveDB().lookup(id.Model, id.Firmware)
	raw.logs = map[string][]byte{}
	collectExtraLogs(s.readLogExt, id.Model, family, raw.logs)
	return raw, nil
}

// ataNonData sends an ATA command without data transfer (e.g. starting a self-test).
func (s *satDev) ataNonData(cmd, features, lbaLow, lbaMid, lbaHigh byte) error {
	cdb := make([]byte, 16)
	cdb[0] = 0x85
	cdb[1] = 3 << 1 // protocol 3 = non-data
	cdb[2] = 0x00   // no transfer
	cdb[4] = features
	cdb[8] = lbaLow
	cdb[10] = lbaMid
	cdb[12] = lbaHigh
	cdb[14] = cmd
	if err := s.command(cdb, nil, 15000); err != nil {
		if errors.Is(err, errCmdFailed) {
			if sense := s.senseString(); sense != "" {
				return fmt.Errorf("%w (%s)", err, sense)
			}
		}
		return err
	}
	return nil
}

// readLogExt sends READ LOG EXT (48-bit, PIO data-in) through ATA PASS-THROUGH (16).
func (s *satDev) readLogExt(addr byte, page uint16, count int) ([]byte, error) {
	data := make([]byte, 512*count)
	cdb := make([]byte, 16)
	cdb[0] = 0x85
	cdb[1] = 4<<1 | 1 // PIO data-in, EXTEND (48-bit)
	cdb[2] = 0x0E     // T_DIR=in, BYT_BLOK=1, T_LENGTH=sector count
	cdb[5] = byte(count >> 8)
	cdb[6] = byte(count)
	cdb[8] = addr            // LBA 7:0   – log address
	cdb[9] = byte(page >> 8) // LBA 39:32 – page number 15:8
	cdb[10] = byte(page)     // LBA 15:8  – page number 7:0
	cdb[14] = 0x2F           // READ LOG EXT
	if err := s.command(cdb, data, 10000); err != nil {
		return nil, err
	}
	return data, nil
}

// ---- decoding -------------------------------------------------------------

type ataIdentity struct {
	Model, Serial, Firmware      string
	Sectors                      uint64
	LogicalSize                  int
	Rotation                     *int
	SataMax, SataCur             string
	FormFactor                   string
	SmartSupported, SmartEnabled bool
}

func identWord(b []byte, w int) uint16 { return binary.LittleEndian.Uint16(b[w*2:]) }

// ataString decodes an IDENTIFY string field (bytes swapped within words).
func ataString(b []byte, from, words int) string {
	out := make([]byte, 0, words*2)
	for w := from; w < from+words; w++ {
		out = append(out, b[w*2+1], b[w*2])
	}
	return strings.TrimSpace(string(out))
}

func parseIdentify(b []byte) ataIdentity {
	id := ataIdentity{
		Serial:      ataString(b, 10, 10),
		Firmware:    ataString(b, 23, 4),
		Model:       ataString(b, 27, 20),
		LogicalSize: 512,
	}
	if identWord(b, 83)&(1<<10) != 0 { // 48-bit LBA
		id.Sectors = uint64(identWord(b, 100)) | uint64(identWord(b, 101))<<16 | uint64(identWord(b, 102))<<32 | uint64(identWord(b, 103))<<48
	} else {
		id.Sectors = uint64(identWord(b, 60)) | uint64(identWord(b, 61))<<16
	}
	if w := identWord(b, 106); w&0xC000 == 0x4000 && w&(1<<12) != 0 {
		id.LogicalSize = int(uint32(identWord(b, 117))|uint32(identWord(b, 118))<<16) * 2
	}
	switch r := int(identWord(b, 217)); {
	case r == 1:
		zero := 0
		id.Rotation = &zero
	case r >= 0x0401 && r < 0xFFFF:
		id.Rotation = &r
	}
	gen := func(v uint16) string {
		switch v {
		case 1:
			return "1.5 Gb/s"
		case 2:
			return "3.0 Gb/s"
		case 3:
			return "6.0 Gb/s"
		}
		return ""
	}
	if w := identWord(b, 76); w != 0 && w != 0xFFFF {
		for g := uint16(3); g >= 1; g-- {
			if w&(1<<g) != 0 {
				id.SataMax = gen(g)
				break
			}
		}
		id.SataCur = gen((identWord(b, 77) >> 1) & 7)
	}
	id.FormFactor = map[uint16]string{1: `5.25"`, 2: `3.5"`, 3: `2.5"`, 4: `1.8"`, 5: `< 1.8"`}[identWord(b, 168)&0xF]
	id.SmartSupported = identWord(b, 82)&1 != 0
	id.SmartEnabled = identWord(b, 85)&1 != 0
	return id
}

var selfTestTypes = map[byte]string{
	1: "Short offline", 2: "Extended offline", 3: "Conveyance offline", 4: "Selective offline",
	0x7F: "Abort offline test", 0x81: "Short captive", 0x82: "Extended captive", 0x83: "Conveyance captive", 0x84: "Selective captive",
}

var selfTestStatus = []string{
	"Completed without error", "Aborted by host", "Interrupted (host reset)", "Fatal or unknown error",
	"Completed: unknown failure", "Completed: electrical failure", "Completed: servo/seek failure",
	"Completed: read failure", "Completed: handling damage", "", "", "", "", "", "", "Self-test in progress",
}

// toSmartData converts raw sectors into the same structure smartctl's JSON
// produces, so report and health logic are shared.
func (raw *usbSMARTRaw) toSmartData(db *driveDB) *SmartData {
	id := parseIdentify(raw.identify)
	s := &SmartData{ModelName: id.Model, SerialNumber: id.Serial, FirmwareVersion: id.Firmware}
	s.Raw = map[string][]byte{}
	for name, b := range map[string][]byte{
		"ata_identify": raw.identify, "ata_smart_data": raw.data, "ata_smart_thresholds": raw.thresh,
		"ata_selftest_log": raw.selftest, "ata_error_log": raw.errlog,
	} {
		if b != nil {
			s.Raw[name] = b
		}
	}
	s.Device.Protocol = "ATA"
	s.Device.Type = "sat (smartdisk)"
	s.UserCapacity.Bytes = int64(id.Sectors) * int64(id.LogicalSize)
	s.LogicalBlockSize = id.LogicalSize
	s.RotationRate = id.Rotation
	s.FormFactor.Name = id.FormFactor
	if id.SataMax != "" {
		s.SataVersion.String = "SATA"
		s.InterfaceSpeed.Max.String = id.SataMax
		s.InterfaceSpeed.Current.String = id.SataCur
	}
	if raw.data == nil {
		return s
	}

	s.AtaSmartData = selfTestState(raw.data)
	defs, family, warning := db.lookup(id.Model, id.Firmware)
	s.ModelFamily = family
	s.DBWarning = warning
	if len(raw.logs) > 0 {
		for k, v := range raw.logs {
			s.Raw[k] = v
		}
		s.DevStats, s.Farm = parseExtraLogs(raw.logs)
	}
	thresholds := map[byte]int{}
	if raw.thresh != nil {
		for i := 0; i < 30; i++ {
			e := raw.thresh[2+i*12:]
			if e[0] != 0 {
				thresholds[e[0]] = int(e[1])
			}
		}
	}
	failing := false
	for i := 0; i < 30; i++ {
		e := raw.data[2+i*12 : 2+i*12+12]
		if e[0] == 0 {
			continue
		}
		var rb [7]byte
		copy(rb[:], e[5:12])
		def, ok := defs[int(e[0])]
		if !ok {
			def = attrDef{Format: "raw48", Name: "Unknown_Attribute"}
		}
		val, str := rawValue(rb, def.Format)
		a := AtaAttr{ID: int(e[0]), Name: def.Name, Value: int(e[3]), Worst: int(e[4])}
		a.Flags.Prefailure = binary.LittleEndian.Uint16(e[1:])&1 != 0
		a.Raw.Value, a.Raw.String = val, str
		if t, ok := thresholds[e[0]]; ok {
			a.Thresh = t
			if t > 0 && t < 0xFE && a.Value <= t {
				a.WhenFailed = "now"
				failing = failing || a.Flags.Prefailure
			} else if t > 0 && t < 0xFE && a.Worst <= t {
				a.WhenFailed = "past"
			}
		}
		s.AtaSmartAttributes.Table = append(s.AtaSmartAttributes.Table, a)

		switch {
		case a.ID == 9 && strings.HasPrefix(a.Name, "Power_On") && val <= 0xFFFFFF:
			s.PowerOnTime = &struct {
				Hours   int64 `json:"hours"`
				Minutes int   `json:"minutes"`
			}{Hours: val}
		case a.ID == 12:
			v := val
			s.PowerCycleCount = &v
		case (a.ID == 194 || (a.ID == 190 && s.Temperature == nil)) && val > 0 && val < 100:
			s.Temperature = &struct {
				Current int `json:"current"`
			}{int(val)}
		}
	}
	if raw.thresh != nil {
		s.SmartStatus = &struct {
			Passed bool `json:"passed"`
		}{!failing}
	}

	if b := raw.selftest; b != nil && checksumOK(b) {
		latest := int(b[508]) // 1-based index of the newest entry
		for k := 0; k < 21 && latest > 0; k++ {
			idx := (latest - 1 - k + 21) % 21
			e := b[2+idx*24 : 2+idx*24+24]
			if e[0] == 0 && e[1] == 0 {
				continue
			}
			var t SelfTest
			t.Type.String = selfTestTypes[e[0]]
			if t.Type.String == "" {
				t.Type.String = fmt.Sprintf("type 0x%02X", e[0])
			}
			st := e[1] >> 4
			t.Status.String = selfTestStatus[st]
			switch {
			case st == 0:
				ok := true
				t.Status.Passed = &ok
			case st >= 3 && st <= 8:
				bad := false
				t.Status.Passed = &bad
			}
			t.LifetimeHours = int64(binary.LittleEndian.Uint16(e[2:]))
			s.AtaSmartSelfTestLog.Standard.Table = append(s.AtaSmartSelfTestLog.Standard.Table, t)
		}
	}
	if b := raw.errlog; b != nil && checksumOK(b) {
		s.AtaSmartErrorLog.Summary.Count = int(binary.LittleEndian.Uint16(b[452:]))
	}
	return s
}

// cmdUSB: `sudo smartdisk usb [disk]`
func cmdUSB(args []string) int {
	if len(args) > 1 {
		fmt.Fprintln(os.Stderr, "Usage: sudo smartdisk usb [<disk>]")
		return 2
	}
	if os.Geteuid() != 0 {
		fmt.Fprintf(os.Stderr, "SMART over USB needs root privileges because the macOS driver is briefly detached:\n  sudo %s usb %s\n", os.Args[0], strings.Join(args, " "))
		return 1
	}
	var d *Disk
	if len(args) == 0 {
		if !interactive() {
			fmt.Fprintln(os.Stderr, "Usage: sudo smartdisk usb <disk>")
			return 2
		}
		chosen, err := pickDisks(false)
		if errors.Is(err, errQuit) {
			return 0
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 1
		}
		d = chosen[0]
	} else {
		var err error
		if d, err = getDisk(args[0]); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 1
		}
	}
	if d.USB == nil {
		fmt.Fprintf(os.Stderr, "%s is not a USB disk – use: smartdisk info %s\n", d.ID, d.ID)
		return 1
	}

	logf := func(f string, a ...any) { fmt.Fprintln(os.Stderr, col(cDim, "  "+fmt.Sprintf(f, a...))) }
	t0 := time.Now()
	raw, err := readUSBSMART(d, logf)
	logf("done in %.1f s", time.Since(t0).Seconds())
	fmt.Fprintln(os.Stderr)
	var s *SmartData
	if raw != nil && raw.identify != nil {
		s = raw.toSmartData(loadDriveDB())
		s.Source = "USB (ATA PASS-THROUGH)"
	}
	printReport(d, s, err)
	offerUpload(d, s)
	if err != nil && !s.hasSMART() {
		fmt.Fprintln(os.Stderr, col(cYellow, "SMART over USB failed: "+err.Error()))
		return 1
	}
	switch evaluate(s).Level {
	case LevelBad:
		return 3
	case LevelCaution:
		return 4
	}
	return 0
}
