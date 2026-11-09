// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// Disk is a physical whole disk as macOS sees it.
type Disk struct {
	ID          string // e.g. "disk4"
	Model       string
	Protocol    string // USB, PCI-Express, Apple Fabric, SATA, Thunderbolt …
	SMARTStatus string // diskutil: Verified, Failing, Not Supported
	Size        int64
	BlockSize   int64
	Internal    bool
	SolidState  *bool
	USB         *USBInfo
}

// USBInfo describes the USB device a disk is attached through.
type USBInfo struct {
	Vendor, Product, Serial string
	VendorID, ProductID     int64
	Speed                   int64 // IOKit "Device Speed"
}

var diskIDRe = regexp.MustCompile(`^disk\d+(s\d+)*$`)

// normalizeDiskID accepts "disk4", "/dev/disk4", "/dev/rdisk4s1" etc.
func normalizeDiskID(s string) (string, error) {
	s = strings.TrimPrefix(s, "/dev/")
	if strings.HasPrefix(s, "rdisk") {
		s = s[1:]
	}
	if !diskIDRe.MatchString(s) {
		return "", fmt.Errorf("%q is not a valid disk identifier (example: disk4)", s)
	}
	return s, nil
}

func looksLikeDisk(s string) bool {
	_, err := normalizeDiskID(s)
	return err == nil
}

// listDisks returns all physical whole disks.
func listDisks() ([]*Disk, error) {
	v, err := runPlist("diskutil", "list", "-plist", "physical")
	if err != nil {
		return nil, err
	}
	m, _ := v.(map[string]any)
	ids, _ := m["WholeDisks"].([]any)
	var disks []*Disk
	for _, id := range ids {
		s, ok := id.(string)
		if !ok {
			continue
		}
		d, err := getDisk(s)
		if err != nil {
			return nil, err
		}
		disks = append(disks, d)
	}
	return disks, nil
}

// getDisk resolves an identifier (whole disk or partition) to its physical disk.
func getDisk(id string) (*Disk, error) {
	id, err := normalizeDiskID(id)
	if err != nil {
		return nil, err
	}
	v, err := runPlist("diskutil", "info", "-plist", id)
	if err != nil {
		return nil, fmt.Errorf("disk %s not found: %w", id, err)
	}
	m, ok := v.(map[string]any)
	if !ok || pStr(m, "DeviceIdentifier") == "" {
		return nil, fmt.Errorf("disk %s not found", id)
	}
	if parent := pStr(m, "ParentWholeDisk"); parent != "" && parent != pStr(m, "DeviceIdentifier") {
		return getDisk(parent)
	}
	if pStr(m, "VirtualOrPhysical") == "Virtual" {
		return nil, fmt.Errorf("%s is a virtual disk (e.g. an APFS container or disk image) – "+
			"please choose the physical disk, see `smartdisk list`", id)
	}

	d := &Disk{
		ID:          pStr(m, "DeviceIdentifier"),
		Model:       strings.TrimSpace(pStr(m, "MediaName")),
		Protocol:    pStr(m, "BusProtocol"),
		SMARTStatus: pStr(m, "SMARTStatus"),
		Size:        pInt(m, "TotalSize"),
		BlockSize:   pInt(m, "DeviceBlockSize"),
	}
	if d.Size == 0 {
		d.Size = pInt(m, "Size")
	}
	if d.BlockSize == 0 {
		d.BlockSize = 512
	}
	d.Internal, _ = pBool(m, "Internal")
	if ss, ok := pBool(m, "SolidState"); ok {
		d.SolidState = &ss
	}
	if d.Protocol == "USB" {
		d.USB = findUSB(d.ID)
	}
	return d, nil
}

var usbTree []any

// findUSB walks the IOUSBHostDevice registry tree and returns the USB device
// that is the nearest ancestor of the given BSD disk.
func findUSB(bsd string) *USBInfo {
	if usbTree == nil {
		v, err := runPlist("ioreg", "-a", "-r", "-c", "IOUSBHostDevice", "-l", "-w0")
		if err != nil {
			return nil
		}
		usbTree, _ = v.([]any)
	}
	for _, n := range usbTree {
		if dev := searchUSB(n, nil, bsd); dev != nil {
			info := &USBInfo{
				Vendor:    strings.TrimSpace(pStr(dev, "USB Vendor Name")),
				Product:   strings.TrimSpace(pStr(dev, "USB Product Name")),
				Serial:    strings.TrimSpace(pStr(dev, "USB Serial Number")),
				VendorID:  pInt(dev, "idVendor"),
				ProductID: pInt(dev, "idProduct"),
				Speed:     pInt(dev, "Device Speed"),
			}
			return info
		}
	}
	return nil
}

func searchUSB(node any, dev map[string]any, bsd string) map[string]any {
	m, ok := node.(map[string]any)
	if !ok {
		return nil
	}
	if pStr(m, "IOObjectClass") == "IOUSBHostDevice" {
		dev = m
	}
	if pStr(m, "BSD Name") == bsd {
		return dev
	}
	children, _ := m["IORegistryEntryChildren"].([]any)
	for _, c := range children {
		if r := searchUSB(c, dev, bsd); r != nil {
			return r
		}
	}
	return nil
}

func (u *USBInfo) speedString() string {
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

// decodedSerial: many bridges (e.g. Western Digital) report the drive serial
// as a hex-encoded ASCII string. Returns the decoded form if it is plausible.
func decodedSerial(s string) string {
	if len(s) < 8 || len(s)%2 != 0 {
		return ""
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return ""
	}
	for _, c := range b {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '-' || c == ' ') {
			return ""
		}
	}
	return strings.TrimSpace(string(b))
}

func (d *Disk) kind() string {
	if d.SolidState == nil {
		return "–"
	}
	if *d.SolidState {
		return "SSD"
	}
	return "HDD"
}
