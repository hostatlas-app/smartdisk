// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package macos is smartdisk's macOS adapter: disk discovery through
// diskutil and the IORegistry, native SMART through IOKit, SMART over USB
// through libusb, and the optional smartctl fallback.
//
// Everything that interprets tool output is a pure function tested against
// recorded (anonymised) output in testdata; only the thin cgo layers in the
// *_darwin.go files talk to the system.
package macos

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/plist"
)

// Runner runs a command and returns its standard output.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

// Exec is the real Runner. A failing command's error includes its stderr.
func Exec(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return out, fmt.Errorf("%s: %s", name, strings.TrimSpace(string(ee.Stderr)))
		}
		return out, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

// Disks discovers physical disks with diskutil and the IORegistry.
type Disks struct {
	Run     Runner
	usbTree []any // IOUSBHostDevice tree, loaded once
	usbErr  error
}

// NewDisks returns a Disks using the real commands.
func NewDisks() *Disks { return &Disks{Run: Exec} }

func (s *Disks) plist(ctx context.Context, name string, args ...string) (any, error) {
	out, err := s.Run(ctx, name, args...)
	if err != nil {
		return nil, err
	}
	return plist.Parse(out)
}

// WholeDisks returns the "WholeDisks" of `diskutil list -plist physical`.
func WholeDisks(list plist.Dict) []string {
	var ids []string
	for _, v := range list.Array("WholeDisks") {
		if s, ok := v.(string); ok && disk.IsID(s) {
			ids = append(ids, s)
		}
	}
	return ids
}

// List returns all physical whole disks.
func (s *Disks) List(ctx context.Context) ([]*disk.Disk, error) {
	v, err := s.plist(ctx, "diskutil", "list", "-plist", "physical")
	if err != nil {
		return nil, err
	}
	d, _ := v.(plist.Dict)
	var disks []*disk.Disk
	for _, id := range WholeDisks(d) {
		dk, err := s.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		disks = append(disks, dk)
	}
	return disks, nil
}

// Info is the part of `diskutil info -plist` smartdisk uses.
type Info struct {
	Disk    *disk.Disk
	Parent  string // ParentWholeDisk if it is another disk
	Virtual bool
}

// ParseInfo interprets `diskutil info -plist <id>`.
func ParseInfo(m plist.Dict) (Info, error) {
	id := m.String("DeviceIdentifier")
	if !disk.IsID(id) {
		return Info{}, errors.New("diskutil returned no valid device identifier")
	}
	var in Info
	if p := m.String("ParentWholeDisk"); p != "" && p != id {
		if !disk.IsID(p) {
			return Info{}, fmt.Errorf("diskutil returned an invalid parent disk %q", p)
		}
		in.Parent = p
	}
	in.Virtual = m.String("VirtualOrPhysical") == "Virtual"
	d := &disk.Disk{
		ID:          id,
		Model:       strings.TrimSpace(m.String("MediaName")),
		Protocol:    m.String("BusProtocol"),
		SMARTStatus: m.String("SMARTStatus"),
		Size:        m.Int("TotalSize"),
		BlockSize:   m.Int("DeviceBlockSize"),
	}
	if d.Size <= 0 {
		d.Size = max(m.Int("Size"), 0)
	}
	if d.BlockSize < 512 {
		d.BlockSize = 512
	}
	d.Internal, _ = m.Bool("Internal")
	if ss, ok := m.Bool("SolidState"); ok {
		d.SolidState = &ss
	}
	in.Disk = d
	return in, nil
}

// maxParentHops bounds the ParentWholeDisk chain (partition → whole disk is
// one hop; a loop in diskutil's answers must not recurse forever).
const maxParentHops = 4

// Get resolves an identifier (whole disk or partition) to its physical disk.
func (s *Disks) Get(ctx context.Context, id string) (*disk.Disk, error) {
	id, err := disk.NormalizeID(id)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for hop := 0; ; hop++ {
		if seen[id] || hop > maxParentHops {
			return nil, fmt.Errorf("cannot resolve the physical disk of %s (parent chain loops)", id)
		}
		seen[id] = true
		v, err := s.plist(ctx, "diskutil", "info", "-plist", id)
		if err != nil {
			return nil, fmt.Errorf("disk %s not found: %w", id, err)
		}
		m, ok := v.(plist.Dict)
		if !ok {
			return nil, fmt.Errorf("disk %s not found", id)
		}
		in, err := ParseInfo(m)
		if err != nil {
			return nil, fmt.Errorf("disk %s: %w", id, err)
		}
		if in.Parent != "" {
			id = in.Parent
			continue
		}
		if in.Virtual {
			return nil, fmt.Errorf("%s is a virtual disk (e.g. an APFS container or disk image) – "+
				"please choose the physical disk, see `smartdisk list`", id)
		}
		if in.Disk.Protocol == "USB" {
			in.Disk.USB = s.findUSB(ctx, in.Disk.ID)
		}
		return in.Disk, nil
	}
}

func (s *Disks) findUSB(ctx context.Context, bsd string) *disk.USB {
	if s.usbTree == nil && s.usbErr == nil {
		v, err := s.plist(ctx, "ioreg", "-a", "-r", "-c", "IOUSBHostDevice", "-l", "-w0")
		s.usbTree, _ = v.([]any)
		s.usbErr = err
		if err == nil && s.usbTree == nil {
			s.usbErr = errors.New("ioreg: unexpected output")
		}
	}
	return FindUSB(s.usbTree, bsd)
}

// FindUSB returns the USB device that is the nearest IOUSBHostDevice ancestor
// of the BSD disk in an `ioreg -a -r -c IOUSBHostDevice -l` tree (hubs are
// IOUSBHostDevices too, so the nearest one is the adapter), or nil.
func FindUSB(tree []any, bsd string) *disk.USB {
	for _, n := range tree {
		if dev := searchUSB(n, nil, bsd, 0); dev != nil {
			return &disk.USB{
				Vendor:    strings.TrimSpace(dev.String("USB Vendor Name")),
				Product:   strings.TrimSpace(dev.String("USB Product Name")),
				Serial:    strings.TrimSpace(dev.String("USB Serial Number")),
				VendorID:  u16(dev.Int("idVendor")),
				ProductID: u16(dev.Int("idProduct")),
				Speed:     int(dev.Int("Device Speed")),
			}
		}
	}
	return nil
}

func u16(v int64) uint16 {
	if v < 0 || v > 0xFFFF {
		return 0
	}
	return uint16(v)
}

func searchUSB(node any, dev plist.Dict, bsd string, depth int) plist.Dict {
	m, ok := node.(plist.Dict)
	if !ok || depth > plist.MaxDepth {
		return nil
	}
	if m.String("IOObjectClass") == "IOUSBHostDevice" {
		dev = m
	}
	if m.String("BSD Name") == bsd {
		return dev
	}
	for _, c := range m.Array("IORegistryEntryChildren") {
		if r := searchUSB(c, dev, bsd, depth+1); r != nil {
			return r
		}
	}
	return nil
}

// HostDisks returns the physical whole disks a volume lives on, from
// `diskutil info -plist <volume>`: an APFS volume names the physical stores
// of its container, any other volume its parent disk.
func HostDisks(m plist.Dict) []string {
	var out []string
	add := func(id string) {
		if id = disk.WholeDisk(id); disk.IsID(id) && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, v := range m.Array("APFSPhysicalStores") {
		if d, ok := v.(plist.Dict); ok {
			add(d.String("APFSPhysicalStore"))
		}
	}
	if len(out) == 0 {
		add(m.String("ParentWholeDisk"))
	}
	return out
}

// HostDisks asks diskutil on which physical disks a volume ("disk3s1") lives.
func (s *Disks) HostDisks(ctx context.Context, volume string) ([]string, error) {
	v, err := s.plist(ctx, "diskutil", "info", "-plist", volume)
	if err != nil {
		return nil, err
	}
	d, _ := v.(plist.Dict)
	return HostDisks(d), nil
}

// Volumes unmounts and mounts disks with diskutil (sat.Volumes).
type Volumes struct{ Run Runner }

// Unmount unmounts all volumes of a disk.
func (v Volumes) Unmount(id string) error {
	_, err := v.Run(context.Background(), "diskutil", "unmountDisk", id)
	return err
}

// Mount mounts the volumes of a disk again.
func (v Volumes) Mount(id string) error {
	_, err := v.Run(context.Background(), "diskutil", "mountDisk", id)
	return err
}

// Format erases a disk into one volume. With spec.Size > 0 the volume only
// covers the first Size bytes and the rest stays unused – for a counterfeit
// stick, the part that exists.
func (v Volumes) Format(id string, spec disk.FormatSpec) error {
	f := spec.FS
	args := []string{"eraseDisk", f.Diskutil(), spec.Name, f.Scheme(), id}
	if spec.Size > 0 {
		args = []string{"partitionDisk", id, "2", f.Scheme(), f.Diskutil(), spec.Name, fmt.Sprintf("%dB", spec.Size), "Free Space", "UNUSED", "R"}
	}
	_, err := v.Run(context.Background(), "diskutil", args...)
	return err
}

// Volumes lists the volumes of a whole disk: its partitions, and for an
// APFS partition the volumes of the container on it.
func (s *Disks) Volumes(ctx context.Context, id string) ([]disk.Volume, error) {
	list, err := s.plist(ctx, "diskutil", "list", "-plist", id)
	if err != nil {
		return nil, err
	}
	apfs, err := s.plist(ctx, "diskutil", "apfs", "list", "-plist")
	if err != nil {
		apfs = plist.Dict{} // no APFS at all is fine
	}
	l, _ := list.(plist.Dict)
	a, _ := apfs.(plist.Dict)
	return ParseVolumes(l, a, isBackupFolder), nil
}

// isBackupFolder reports whether a mounted HFS+ volume holds Time Machine backups.
func isBackupFolder(mount string) bool {
	_, err := os.Stat(filepath.Join(mount, "Backups.backupdb"))
	return err == nil
}

// ParseVolumes combines `diskutil list -plist <disk>` and `diskutil apfs list
// -plist`. backupAt tells whether a mounted volume holds Time Machine backups.
func ParseVolumes(list, apfs plist.Dict, backupAt func(mount string) bool) []disk.Volume {
	containers := map[string][]any{} // physical store → volumes
	for _, c := range apfs.Array("Containers") {
		cd, _ := c.(plist.Dict)
		for _, st := range cd.Array("PhysicalStores") {
			if sd, ok := st.(plist.Dict); ok {
				containers[sd.String("DeviceIdentifier")] = cd.Array("Volumes")
			}
		}
	}
	var out []disk.Volume
	for _, d := range list.Array("AllDisksAndPartitions") {
		dd, _ := d.(plist.Dict)
		for _, p := range dd.Array("Partitions") {
			pd, _ := p.(plist.Dict)
			pid := pd.String("DeviceIdentifier")
			if vols, ok := containers[pid]; ok {
				for _, v := range vols {
					vd, _ := v.(plist.Dict)
					vol := disk.Volume{ID: vd.String("DeviceIdentifier"), Name: vd.String("Name"), Bytes: vd.Int("CapacityInUse")}
					for _, r := range vd.Array("Roles") {
						if s, ok := r.(string); ok {
							vol.Roles = append(vol.Roles, s)
						}
					}
					vol.Backup = slices.Contains(vol.Roles, "Backup")
					out = append(out, vol)
				}
				continue
			}
			if pd.String("Content") == "EFI" || pd.String("VolumeName") == "" {
				continue
			}
			vol := disk.Volume{ID: pid, Name: pd.String("VolumeName"), MountPoint: pd.String("MountPoint"), Bytes: pd.Int("Size")}
			vol.Backup = vol.MountPoint != "" && backupAt(vol.MountPoint)
			out = append(out, vol)
		}
	}
	return out
}
