// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package disk describes a physical disk as the operating system reports it,
// independent of how SMART data is read.
package disk

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// Disk is a physical whole disk.
type Disk struct {
	ID          string // e.g. "disk4"
	Model       string // as reported by the OS (often the enclosure's name for USB)
	Protocol    string // USB, PCI-Express, Apple Fabric, SATA, Thunderbolt …
	SMARTStatus string // OS-level SMART state: "Verified", "Failing", "Not Supported" or ""
	Size        int64  // bytes
	BlockSize   int64  // bytes per block, at least 512
	Internal    bool
	SolidState  *bool // nil = unknown
	USB         *USB  // set for disks behind a USB adapter
}

// USB describes the USB device a disk is attached through.
type USB struct {
	Vendor, Product, Serial string
	VendorID, ProductID     uint16
	Speed                   int // IOKit "Device Speed" code
}

// idRe matches macOS identifiers (disk4, disk4s2) and Linux block device
// names: SCSI/SATA/USB (sda, sda1), NVMe (nvme0n1, nvme0n1p2), SD/eMMC
// (mmcblk0, mmcblk0p1) and virtual disks (vda, xvda, hda).
var idRe = regexp.MustCompile(`^(disk\d+(s\d+)*|(sd|vd|xvd|hd)[a-z]+\d*|nvme\d+n\d+(p\d+)?|mmcblk\d+(p\d+)?)$`)

// linuxPart is the partition suffix of a Linux name: sda1 → 1, nvme0n1p2 → p2.
var linuxPart = regexp.MustCompile(`^((?:sd|vd|xvd|hd)[a-z]+)\d+$|^((?:nvme\d+n\d+)|(?:mmcblk\d+))p\d+$`)

// NormalizeID accepts "disk4", "/dev/disk4", "/dev/rdisk4s1", "sda",
// "/dev/nvme0n1" … and returns the identifier without /dev/ and without
// the raw-device "r".
func NormalizeID(s string) (string, error) {
	s = strings.TrimPrefix(s, "/dev/")
	if strings.HasPrefix(s, "rdisk") {
		s = s[1:]
	}
	if !idRe.MatchString(s) {
		return "", fmt.Errorf("%q is not a valid disk identifier (example: disk4)", s)
	}
	return s, nil
}

// IsID reports whether s looks like a disk identifier.
func IsID(s string) bool {
	_, err := NormalizeID(s)
	return err == nil
}

// WholeDisk returns the whole-disk part of an identifier ("disk4s2" →
// "disk4", "sda1" → "sda", "nvme0n1p2" → "nvme0n1").
func WholeDisk(id string) string {
	if m := linuxPart.FindStringSubmatch(id); m != nil {
		return m[1] + m[2]
	}
	rest, ok := strings.CutPrefix(id, "disk")
	if !ok {
		return id
	}
	if i := strings.IndexByte(rest, 's'); i >= 0 {
		return id[:len("disk")+i]
	}
	return id
}

// Kind is "SSD", "HDD" or "–" when unknown.
func (d *Disk) Kind() string {
	switch {
	case d.SolidState == nil:
		return "–"
	case *d.SolidState:
		return "SSD"
	}
	return "HDD"
}

// Location is "internal" or "external".
func (d *Disk) Location() string {
	if d.Internal {
		return "internal"
	}
	return "external"
}

// SpeedString names the USB link speed.
func (u *USB) SpeedString() string {
	switch u.Speed {
	case 0:
		return "USB 1 (1.5 Mbit/s)"
	case 1:
		return "USB 1 (12 Mbit/s)"
	case 2:
		return "USB 2 (480 Mbit/s)"
	case 3:
		return "USB 3 (5 Gbit/s)"
	case 4:
		return "USB 3 (10 Gbit/s)"
	case 5:
		return "USB 3 (20 Gbit/s)"
	}
	return fmt.Sprintf("USB (speed code %d)", u.Speed)
}

// DriveSerial returns the serial number of the drive inside the enclosure as
// far as the USB descriptor reveals it. Many bridges (e.g. Western Digital)
// report the drive serial hex-encoded; placeholders such as "012345678966"
// are not drive serials and yield "".
func (u *USB) DriveSerial() string {
	s := u.Serial
	if dec := decodeHexSerial(s); dec != "" {
		s = dec
	}
	if !LooksLikeDriveSerial(s) {
		return ""
	}
	return s
}

// decodeHexSerial decodes a hex-encoded ASCII serial; "" if implausible.
func decodeHexSerial(s string) string {
	if len(s) < 8 || len(s)%2 != 0 {
		return ""
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return ""
	}
	for _, c := range b {
		if (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && c != '-' && c != ' ' {
			return ""
		}
	}
	return strings.TrimSpace(string(b))
}

// LooksLikeDriveSerial filters out placeholder serials of USB bridges
// (all digits such as 012345678966, all zeros, very short strings).
func LooksLikeDriveSerial(s string) bool {
	if len(s) < 6 {
		return false
	}
	digits, letters := 0, 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
			letters++
		}
	}
	return letters > 0 && digits > 0
}

// Volume is a volume on a disk, as the user knows it.
type Volume struct {
	ID         string   // e.g. "disk5s8"
	Name       string   // "Buddy1"
	MountPoint string   // "/Volumes/Buddy1", "" when not mounted
	Bytes      int64    // size of the partition, or used space of an APFS volume
	Roles      []string // APFS roles: "System", "Data", "Backup" …
	Backup     bool     // holds Time Machine backups
}

// System reports whether the volume is a macOS system volume.
func (v Volume) System() bool {
	for _, r := range v.Roles {
		if r == "System" {
			return true
		}
	}
	return false
}

// infrastructure roles are volumes macOS creates for itself.
var infrastructure = map[string]bool{"Preboot": true, "Recovery": true, "VM": true, "Update": true, "xART": true, "Hardware": true}

// Visible reports whether a person would recognize the volume as theirs:
// not one of the volumes macOS creates around a system.
func (v Volume) Visible() bool {
	for _, r := range v.Roles {
		if infrastructure[r] {
			return false
		}
	}
	return v.Name != ""
}

// Important is a disk whose loss hurts more than its data: it starts a
// Mac, or holds Time Machine backups.
func Important(vols []Volume) (bootable, backup bool) {
	for _, v := range vols {
		bootable = bootable || v.System()
		backup = backup || v.Backup
	}
	return bootable, backup
}
