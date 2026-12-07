// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package linux

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/disk"
)

// Mount is one line of /proc/self/mountinfo.
type Mount struct {
	Dev     string // "8:1" (major:minor; 0:x for btrfs subvolumes and virtual file systems)
	Point   string // where it is mounted
	FSType  string
	Source  string // "/dev/sda1", "tmpfs" …
	Options string // per-mount options ("rw,nosuid,relatime")
}

// ParseMountinfo reads /proc/self/mountinfo.
func ParseMountinfo(r io.Reader) []Mount {
	var out []Mount
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		sep := slices.Index(f, "-")
		if sep < 6 || len(f) < sep+3 {
			continue
		}
		out = append(out, Mount{Dev: f[2], Point: unescape(f[4]), Options: f[5], FSType: f[sep+1], Source: unescape(f[sep+2])})
	}
	return out
}

// unescape decodes the octal escapes of mountinfo (\040 is a space).
func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// readMounts reads the mount table (nil when it cannot be read).
func readMounts(path string) []Mount {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	return ParseMountinfo(f)
}

// part is a partition, or the whole disk when it holds a file system itself.
type part struct {
	Name string
	Dev  string // major:minor
	Size int64
}

// parts lists the partitions of a whole disk; a disk without partitions is
// its own single "partition" (a stick formatted without a partition table).
func (s Sysfs) parts(name string) []part {
	dir := filepath.Join(s.Root, "block", name)
	var out []part
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if _, err := os.Stat(filepath.Join(p, "partition")); err == nil {
			out = append(out, part{Name: e.Name(), Dev: readString(filepath.Join(p, "dev")), Size: readInt(filepath.Join(p, "size")) * 512})
		}
	}
	if len(out) == 0 {
		out = append(out, part{Name: name, Dev: readString(filepath.Join(dir, "dev")), Size: readInt(filepath.Join(dir, "size")) * 512})
	}
	return out
}

// devs are the major:minor numbers and names of a block device and
// everything built on it (LVM volumes, LUKS containers, RAID arrays – the
// "holders").
func (s Sysfs) devs(name string, depth int) []string {
	dir := filepath.Join(s.Root, "class", "block", name)
	out := []string{readString(filepath.Join(dir, "dev")), name}
	if depth > 8 {
		return out
	}
	holders, _ := os.ReadDir(filepath.Join(dir, "holders"))
	for _, h := range holders {
		out = append(out, s.devs(h.Name(), depth+1)...)
	}
	return out
}

// on reports whether a mount lies on one of devs: by its device number, or –
// for btrfs, whose mounts carry anonymous numbers (0:x) – by its source
// device (/dev/sda2, /dev/mapper/root → dm-0).
func on(m Mount, devs []string) bool {
	if slices.Contains(devs, m.Dev) {
		return true
	}
	if !strings.HasPrefix(m.Dev, "0:") || !strings.HasPrefix(m.Source, "/dev/") {
		return false
	}
	src := m.Source
	if real, err := filepath.EvalSymlinks(src); err == nil {
		src = real
	}
	return slices.Contains(devs, filepath.Base(src))
}

// labels maps partition names to their file system labels
// (/dev/disk/by-label, kept by udev).
func labels(byLabel string) map[string]string {
	out := map[string]string{}
	entries, _ := os.ReadDir(byLabel)
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join(byLabel, e.Name()))
		if err != nil {
			continue
		}
		out[filepath.Base(target)] = udevUnescape(e.Name())
	}
	return out
}

// udevUnescape decodes udev's \xNN escapes ("My\x20Disk").
func udevUnescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) && s[i+1] == 'x' {
			if n, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// systemMounts hold the running Linux system; a disk with one of them is
// treated like a Mac's startup disk.
var systemMounts = map[string]bool{"/": true, "/boot": true, "/boot/efi": true, "/usr": true}

// Volumes lists the volumes of a whole disk with their mount points.
func (s Sysfs) Volumes(name string, mounts []Mount, byLabel string) []disk.Volume {
	lbl := labels(byLabel)
	var out []disk.Volume
	for _, p := range s.parts(name) {
		v := disk.Volume{ID: p.Name, Name: lbl[p.Name], Bytes: p.Size}
		devs := s.devs(p.Name, 0)
		for _, m := range mounts {
			if !on(m, devs) {
				continue
			}
			if v.MountPoint == "" || len(m.Point) < len(v.MountPoint) {
				v.MountPoint = m.Point
			}
			if systemMounts[m.Point] && !slices.Contains(v.Roles, "System") {
				v.Roles = append(v.Roles, "System")
			}
		}
		if v.Name == "" && v.MountPoint != "" {
			v.Name = filepath.Base(v.MountPoint)
			if v.MountPoint == "/" {
				v.Name = "/"
			}
		}
		out = append(out, v)
	}
	return out
}

// mountedOn returns the mounts of a disk, deepest mount point first (the
// order to unmount them in).
func (s Sysfs) mountedOn(name string, mounts []Mount) []Mount {
	var devs []string
	for _, p := range s.parts(name) {
		devs = append(devs, s.devs(p.Name, 0)...)
	}
	var out []Mount
	for _, m := range mounts {
		if on(m, devs) {
			out = append(out, m)
		}
	}
	slices.SortStableFunc(out, func(a, b Mount) int { return len(b.Point) - len(a.Point) })
	return out
}

// HostDisks returns the physical whole disks under a block device, following
// partitions to their disk and device-mapper / RAID devices to their
// members ("slaves").
func (s Sysfs) HostDisks(name string) []string {
	var out []string
	s.hostDisks(name, 0, &out)
	return out
}

func (s Sysfs) hostDisks(name string, depth int, out *[]string) {
	if depth > 8 {
		return
	}
	dir := filepath.Join(s.Root, "class", "block", name)
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return
	}
	if _, err := os.Stat(filepath.Join(real, "partition")); err == nil {
		name = filepath.Base(filepath.Dir(real))
	}
	slaves, _ := os.ReadDir(filepath.Join(real, "slaves"))
	for _, sl := range slaves {
		s.hostDisks(sl.Name(), depth+1, out)
	}
	if len(slaves) == 0 && physical(name) && !slices.Contains(*out, name) {
		*out = append(*out, name)
	}
}

// DevName is the block device of a major:minor number ("" if unknown).
func (s Sysfs) DevName(dev string) string {
	real, err := filepath.EvalSymlinks(filepath.Join(s.Root, "dev", "block", dev))
	if err != nil {
		return ""
	}
	return filepath.Base(real)
}

// MajorMinor splits a Linux dev_t (glibc's encoding).
func MajorMinor(dev uint64) string {
	major := (dev>>8)&0xfff | (dev>>32)&0xfffff000
	minor := dev&0xff | (dev>>12)&0xffffff00
	return strconv.FormatUint(major, 10) + ":" + strconv.FormatUint(minor, 10)
}

// mountOf is the mount a path lies on: the longest mount point that
// contains it.
func mountOf(path string, mounts []Mount) (Mount, bool) {
	var best Mount
	found := false
	for _, m := range mounts {
		if (path == m.Point || strings.HasPrefix(path, strings.TrimSuffix(m.Point, "/")+"/")) && (!found || len(m.Point) >= len(best.Point)) {
			best, found = m, true
		}
	}
	return best, found
}
