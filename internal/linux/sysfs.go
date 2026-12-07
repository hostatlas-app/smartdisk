// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package linux is the Linux implementation of the platform layer: disks
// come from sysfs, SMART data through the kernel's SCSI generic (SG_IO) and
// NVMe admin ioctls – also for USB disks, which the kernel passes ATA
// PASS-THROUGH to without taking them away from the system.
//
// Everything that only interprets files or command results lives in files
// without a build tag, so it is tested on every platform; the system calls
// are in the _linux.go files.
package linux

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/disk"
)

// Sysfs reads the disks the kernel knows from /sys.
type Sysfs struct {
	Root string // "/sys"
}

// nvmePath matches the hidden per-controller paths of multipath NVMe
// namespaces (nvme0c0n1); the namespace itself is nvme0n1.
var nvmePath = regexp.MustCompile(`^nvme\d+c\d+n\d+$`)

// physical reports whether a block device name is a whole disk smartdisk
// handles (not a partition, loop, RAM, device-mapper or optical device).
func physical(name string) bool {
	return disk.IsID(name) && disk.WholeDisk(name) == name && !nvmePath.MatchString(name) && !strings.HasPrefix(name, "disk")
}

// List returns the whole disks with media, sorted by name.
func (s Sysfs) List() ([]*disk.Disk, error) {
	entries, err := os.ReadDir(filepath.Join(s.Root, "block"))
	if err != nil {
		return nil, fmt.Errorf("listing disks: %w", err)
	}
	var out []*disk.Disk
	for _, e := range entries {
		if !physical(e.Name()) {
			continue
		}
		d, err := s.Disk(e.Name())
		if err != nil || d.Size == 0 { // an empty card reader has no media
			continue
		}
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b *disk.Disk) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

// ErrNotFound means there is no such disk.
var ErrNotFound = errors.New("disk not found")

// Disk describes one whole disk.
func (s Sysfs) Disk(name string) (*disk.Disk, error) {
	if !physical(name) {
		return nil, fmt.Errorf("%s: %w", name, ErrNotFound)
	}
	dir := filepath.Join(s.Root, "block", name)
	if _, err := os.Stat(filepath.Join(dir, "device")); err != nil {
		return nil, fmt.Errorf("%s: %w", name, ErrNotFound)
	}
	d := &disk.Disk{ID: name, BlockSize: 512}
	d.Size = readInt(filepath.Join(dir, "size")) * 512 // always in 512-byte units
	if bs := readInt(filepath.Join(dir, "queue", "logical_block_size")); bs >= 512 {
		d.BlockSize = bs
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		real = dir
	}
	d.USB = s.usb(real)
	d.Protocol = protocol(name, real, d.USB != nil)
	d.Model = s.model(name, dir)
	removable := readString(filepath.Join(dir, "removable")) == "1"
	sdCard := strings.HasPrefix(name, "mmcblk") && readString(filepath.Join(dir, "device", "type")) != "MMC"
	d.Internal = d.USB == nil && !removable && !sdCard
	// USB bridges, card readers and virtual disks often claim to rotate;
	// only trust the flag for drives the system talks to directly.
	if d.USB == nil && !sdCard && d.Protocol != "Virtual" {
		switch readString(filepath.Join(dir, "queue", "rotational")) {
		case "0":
			d.SolidState = new(true)
		case "1":
			d.SolidState = new(false)
		}
	}
	return d, nil
}

// protocol names the connection the way the macOS side does.
func protocol(name, real string, usb bool) string {
	switch {
	case usb:
		return "USB"
	case strings.HasPrefix(name, "nvme"):
		return "PCI-Express"
	case strings.HasPrefix(name, "mmcblk"):
		return "Secure Digital"
	case strings.HasPrefix(name, "vd"), strings.HasPrefix(name, "xvd"), strings.Contains(real, "/virtio"):
		return "Virtual"
	case strings.Contains(real, "/ata"):
		return "SATA"
	}
	return "SCSI"
}

// model is what the drive (or, behind USB, the bridge) calls itself.
func (s Sysfs) model(name, dir string) string {
	dev := filepath.Join(dir, "device")
	switch {
	case strings.HasPrefix(name, "nvme"):
		return readString(filepath.Join(dev, "model"))
	case strings.HasPrefix(name, "mmcblk"):
		return readString(filepath.Join(dev, "name"))
	case strings.HasPrefix(name, "vd"), strings.HasPrefix(name, "xvd"):
		return "Virtual disk" // virtio and Xen report no model
	}
	vendor := readString(filepath.Join(dev, "vendor"))
	model := readString(filepath.Join(dev, "model"))
	// libata reports every SATA drive with the vendor "ATA".
	if vendor == "" || vendor == "ATA" || strings.HasPrefix(model, vendor) {
		return model
	}
	return vendor + " " + model
}

// usb finds the USB device above a block device in the device tree.
func (s Sysfs) usb(real string) *disk.USB {
	root := filepath.Clean(s.Root)
	for dir := filepath.Dir(real); len(dir) > len(root) && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		vid, err := strconv.ParseUint(readString(filepath.Join(dir, "idVendor")), 16, 16)
		if err != nil {
			continue
		}
		pid, _ := strconv.ParseUint(readString(filepath.Join(dir, "idProduct")), 16, 16)
		return &disk.USB{
			Vendor:    readString(filepath.Join(dir, "manufacturer")),
			Product:   readString(filepath.Join(dir, "product")),
			Serial:    readString(filepath.Join(dir, "serial")),
			VendorID:  uint16(vid),
			ProductID: uint16(pid),
			Speed:     SpeedCode(readString(filepath.Join(dir, "speed"))),
		}
	}
	return nil
}

// SpeedCode turns sysfs' link speed in Mbit/s into IOKit's "Device Speed"
// code, which the rest of smartdisk uses (-1 = unknown).
func SpeedCode(mbps string) int {
	switch mbps {
	case "1.5":
		return 0
	case "12":
		return 1
	case "480":
		return 2
	case "5000":
		return 3
	case "10000":
		return 4
	case "20000":
		return 5
	}
	return -1
}

func readString(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func readInt(p string) int64 {
	n, err := strconv.ParseInt(readString(p), 10, 64)
	if err != nil {
		return 0
	}
	return n
}
