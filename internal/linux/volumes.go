// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package linux

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/hostatlas-app/smartdisk/internal/disk"
)

// Runner runs a command with stdin and returns its combined output.
type Runner func(ctx context.Context, stdin, name string, args ...string) ([]byte, error)

// Exec is the real Runner.
func Exec(ctx context.Context, stdin, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return out, fmt.Errorf("%s: %s", name, lastLine(msg))
		}
		return out, fmt.Errorf("%s: %w", name, err)
	}
	return out, nil
}

func lastLine(s string) string {
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

// Volumes unmounts a disk's file systems and mounts them back where they
// were (Linux has no "diskutil mount"; the mount table says where).
type Volumes struct {
	Sys       Sysfs
	Mountinfo string // "/proc/self/mountinfo"
	Run       Runner
	LookPath  func(string) (string, error)

	mu        sync.Mutex
	unmounted map[string][]Mount
}

// Unmount unmounts every file system on the disk, deepest first.
func (v *Volumes) Unmount(id string) error {
	ms := v.Sys.mountedOn(id, readMounts(v.Mountinfo))
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.unmounted == nil {
		v.unmounted = map[string][]Mount{}
	}
	for _, m := range ms {
		if systemMounts[m.Point] {
			return fmt.Errorf("%s holds the running system (%s) and cannot be unmounted", id, m.Point)
		}
	}
	for _, m := range ms {
		if _, err := v.Run(context.Background(), "", "umount", m.Point); err != nil {
			return fmt.Errorf("unmounting %s: %w", m.Point, err)
		}
		v.unmounted[id] = append(v.unmounted[id], m)
	}
	return nil
}

// Mount mounts back what Unmount took off the disk, outermost first. File
// systems that are gone (the disk was erased) are skipped.
func (v *Volumes) Mount(id string) error {
	v.mu.Lock()
	ms := v.unmounted[id]
	delete(v.unmounted, id)
	v.mu.Unlock()
	var errs []error
	for i := len(ms) - 1; i >= 0; i-- {
		m := ms[i]
		if _, err := v.Run(context.Background(), "", "mount", "-t", m.FSType, "-o", m.Options, m.Source, m.Point); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// mkfs is the tool and its arguments for a file system.
type mkfs struct {
	tool, pkg string
	args      func(name string) []string
	partType  string // MBR partition type
}

var mkfsFor = map[disk.FileSystem]mkfs{
	disk.ExFAT: {"mkfs.exfat", "exfatprogs", func(n string) []string { return []string{"-L", n} }, "7"},
	disk.FAT32: {"mkfs.vfat", "dosfstools", func(n string) []string { return []string{"-F", "32", "-n", strings.ToUpper(n)} }, "c"},
}

// PartitionName is the first partition of a disk: sda → sda1,
// nvme0n1 → nvme0n1p1.
func PartitionName(id string, n int) string {
	if strings.IndexFunc(id[len(id)-1:], unicode.IsDigit) == 0 {
		return fmt.Sprintf("%sp%d", id, n)
	}
	return fmt.Sprintf("%s%d", id, n)
}

var safeID = regexp.MustCompile(`^[a-z0-9]+$`)

// Format erases the disk into one MBR partition with the file system,
// over its first spec.Size bytes (0 = all of it).
func (v *Volumes) Format(id string, spec disk.FormatSpec) error {
	if !safeID.MatchString(id) || !physical(id) {
		return fmt.Errorf("%q is not a whole disk", id)
	}
	m, ok := mkfsFor[spec.FS]
	if !ok {
		return fmt.Errorf("%s cannot be created on Linux – use exfat or fat32", spec.FS.Label())
	}
	if err := spec.FS.CheckName(spec.Name); err != nil {
		return err
	}
	// Check the tools before anything is erased.
	for _, tool := range []string{"wipefs", "sfdisk", m.tool} {
		if _, err := v.LookPath(tool); err != nil {
			hint := "util-linux"
			if tool == m.tool {
				hint = m.pkg
			}
			return fmt.Errorf("%s is not installed – install the %s package first", tool, hint)
		}
	}
	if err := v.Unmount(id); err != nil {
		return err
	}
	ctx := context.Background()
	dev := "/dev/" + id
	if _, err := v.Run(ctx, "", "wipefs", "--all", dev); err != nil {
		return err
	}
	layout := "start=2048, type=" + m.partType
	if spec.Size > 0 {
		layout = fmt.Sprintf("start=2048, size=%dKiB, type=%s", spec.Size/1024-1024, m.partType)
	}
	if _, err := v.Run(ctx, "label: dos\n"+layout+"\n", "sfdisk", "--wipe", "always", "--wipe-partitions", "always", dev); err != nil {
		return err
	}
	_, _ = v.Run(ctx, "", "udevadm", "settle") // wait for the partition's device node; harmless if udev is missing
	part := "/dev/" + PartitionName(id, 1)
	if _, err := v.Run(ctx, "", m.tool, append(m.args(spec.Name), part)...); err != nil {
		return err
	}
	v.mu.Lock()
	delete(v.unmounted, id) // the old file systems are gone
	v.mu.Unlock()
	return nil
}
