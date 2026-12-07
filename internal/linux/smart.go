// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package linux

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/nvme"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// Sources of SMART data read on Linux.
const (
	SourceSGIO = "Linux SG_IO"
	SourceNVMe = "Linux NVMe ioctl"
)

// ErrNoSMART means the kind of disk has no SMART the kernel passes through
// (SD cards, virtual disks).
var ErrNoSMART = errors.New("this kind of disk does not report SMART data")

// ErrNeedRoot means the device could not be opened without root.
var ErrNeedRoot = errors.New("reading SMART on Linux needs root privileges (sudo)")

// SGResult is what the SG_IO ioctl reported for one command.
type SGResult struct {
	Status       uint8  // SCSI status (2 = CHECK CONDITION)
	HostStatus   uint16 // transport errors (1 = no connect, 3 = timeout …)
	DriverStatus uint16
	Sense        []byte
	Resid        int32 // bytes requested but not transferred
}

const (
	scsiCheckCondition = 0x02
	driverSense        = 0x08 // "sense data is valid", comes with CHECK CONDITION
)

// Err interprets the result like the Bulk-Only path does: a rejected
// command wraps sat.ErrCommandFailed and names the sense data.
func (r SGResult) Err() error {
	if r.HostStatus != 0 {
		switch r.HostStatus {
		case 0x01:
			return errors.New("the disk does not respond (no connection)")
		case 0x03:
			return errors.New("the command timed out")
		}
		return fmt.Errorf("the disk's connection reported error 0x%02x", r.HostStatus)
	}
	switch r.Status {
	case 0:
	case scsiCheckCondition:
		if passThroughInfo(r.Sense) {
			break
		}
		if s := sat.FormatSense(r.Sense); s != "" {
			return fmt.Errorf("%w (%s)", sat.ErrCommandFailed, s)
		}
		return sat.ErrCommandFailed
	default:
		return fmt.Errorf("the disk answered with SCSI status 0x%02x", r.Status)
	}
	if r.DriverStatus&^driverSense != 0 {
		return fmt.Errorf("the kernel's SCSI driver reported 0x%02x", r.DriverStatus)
	}
	if r.Resid > 0 {
		return fmt.Errorf("%w: %d bytes missing", sat.ErrShortData, r.Resid)
	}
	return nil
}

// passThroughInfo is the "ATA PASS-THROUGH information available" sense
// (no error, 00/1D) some bridges send for commands that worked.
func passThroughInfo(sense []byte) bool {
	s := sat.FormatSense(sense)
	return s == "Sense 0/00/1D" || s == "Sense 1/00/1D"
}

// NVMeCmd is the kernel's struct nvme_passthru_cmd (72 bytes) without the
// buffer address, which the ioctl wrapper fills in.
type NVMeCmd struct {
	Opcode uint8
	NSID   uint32
	CDW10  uint32
	CDW11  uint32
}

// NVMe admin commands and their parameters.
const (
	nvmeAdminGetLogPage = 0x02
	nvmeAdminIdentify   = 0x06
	nvmeLogHealth       = 0x02
	nvmeCNSController   = 0x01
	nvmeAllNamespaces   = 0xFFFFFFFF
)

// IdentifyController is IDENTIFY with CNS 1 (4096 bytes).
func IdentifyController() NVMeCmd {
	return NVMeCmd{Opcode: nvmeAdminIdentify, CDW10: nvmeCNSController}
}

// HealthLog is GET LOG PAGE 02h (SMART / Health Information, 512 bytes)
// for the whole controller.
func HealthLog() NVMeCmd {
	dwords := uint32(nvme.HealthSize/4 - 1) // NUMDL is zero-based
	return NVMeCmd{Opcode: nvmeAdminGetLogPage, NSID: nvmeAllNamespaces, CDW10: dwords<<16 | nvmeLogHealth}
}

// NVMeStatus turns the status the NVMe ioctl returns into an error.
func NVMeStatus(status uintptr) error {
	if status == 0 {
		return nil
	}
	return fmt.Errorf("the drive rejected the command (NVMe status 0x%03x)", status&0x7ff)
}

// NVMeAdmin runs one admin command with a data-in buffer.
type NVMeAdmin func(cmd NVMeCmd, data []byte) error

// ReadNVMe reads an NVMe drive's identify data and health log.
func ReadNVMe(admin NVMeAdmin) (*smart.Data, error) {
	identify := make([]byte, nvme.IdentifySize)
	if err := admin(IdentifyController(), identify); err != nil {
		return nil, fmt.Errorf("NVMe IDENTIFY: %w", err)
	}
	health := make([]byte, nvme.HealthSize)
	if err := admin(HealthLog(), health); err != nil {
		return nil, fmt.Errorf("NVMe health log: %w", err)
	}
	d, err := nvme.Decode(identify, health)
	if err != nil {
		return nil, err
	}
	d.Source = SourceNVMe
	return d, nil
}

// ReadSAT reads SMART through ATA PASS-THROUGH: from SATA disks, from USB
// disks behind SAT bridges and – with Realtek's vendor command – from NVMe
// SSDs behind Realtek USB adapters. Data comes back together with the error
// when the drive could be identified but not fully read.
func ReadSAT(dev *sat.Device, u *disk.USB, db *drivedb.DB) (*smart.Data, error) {
	nolog := func(string, ...any) {}
	if u != nil {
		if why := sat.Unsupported(u, db); why != "" {
			return nil, errors.New(why)
		}
		if b, ok := db.LookupUSB(u.VendorID, u.ProductID); ok && b.Realtek() {
			identify, health, err := dev.ReadNVMe(nolog)
			if err != nil {
				return nil, err
			}
			d, err := nvme.Decode(identify, health)
			if err != nil {
				return nil, err
			}
			d.Source = SourceSGIO
			return d, nil
		}
	}
	sec, readErr := dev.ReadSectors(db, nolog)
	if sec.Identify == nil {
		return nil, readErr
	}
	d, err := ata.Decode(sec, db)
	if err != nil {
		return nil, errors.Join(readErr, err)
	}
	d.Source = SourceSGIO
	return d, readErr
}

// IsNVMe reports whether a disk is an NVMe namespace the kernel drives
// itself (not one behind a USB adapter).
func IsNVMe(id string) bool { return strings.HasPrefix(id, "nvme") }

// HasSAT reports whether SG_IO can reach the disk's ATA command set.
func HasSAT(id string) bool { return strings.HasPrefix(id, "sd") || strings.HasPrefix(id, "hd") }
