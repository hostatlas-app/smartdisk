// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package linux

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/macos"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// System is the Linux implementation of cli.System.
type System struct {
	Sys       Sysfs
	DB        func() *drivedb.DB
	Mountinfo string
	ByLabel   string
	vols      *Volumes
}

var _ cli.System = (*System)(nil)

// NewSystem returns the real Linux system.
func NewSystem(db func() *drivedb.DB) *System {
	s := &System{Sys: Sysfs{Root: "/sys"}, DB: db, Mountinfo: "/proc/self/mountinfo", ByLabel: "/dev/disk/by-label"}
	s.vols = &Volumes{Sys: s.Sys, Mountinfo: s.Mountinfo, Run: Exec, LookPath: exec.LookPath}
	return s
}

func (s *System) ListDisks(context.Context) ([]*disk.Disk, error) { return s.Sys.List() }

func (s *System) GetDisk(_ context.Context, id string) (*disk.Disk, error) {
	id, err := disk.NormalizeID(id)
	if err != nil {
		return nil, err
	}
	return s.Sys.Disk(disk.WholeDisk(id))
}

// open opens the disk's device node for ioctls.
func open(d *disk.Disk) (*os.File, error) {
	f, err := os.OpenFile("/dev/"+d.ID, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrPermission) {
		return nil, ErrNeedRoot
	}
	return f, err
}

func (s *System) native(d *disk.Disk) (*smart.Data, error) {
	if !IsNVMe(d.ID) && !HasSAT(d.ID) {
		return nil, ErrNoSMART
	}
	f, err := open(d)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if IsNVMe(d.ID) {
		return ReadNVMe(nvmeAdmin(f))
	}
	return ReadSAT(&sat.Device{Exec: sgExec(f)}, d.USB, s.DB())
}

// ReadSMART reads through the kernel; smartctl is only asked when it is
// installed and the kernel path brought nothing.
func (s *System) ReadSMART(ctx context.Context, d *disk.Disk) (*smart.Data, error) {
	data, err := s.native(d)
	if data.HasSMART() || errors.Is(err, ErrNeedRoot) {
		return data, err
	}
	if p := macos.SmartctlPath(); p != "" {
		if sd, serr := (macos.Smartctl{Path: p, Run: macos.Exec}).Read(ctx, "/dev/"+d.ID); sd.HasSMART() {
			return sd, serr
		}
	}
	return data, err
}

func (s *System) StartSelfTest(d *disk.Disk, sub byte) error {
	if IsNVMe(d.ID) {
		return errors.New("self-tests on NVMe drives are not supported yet")
	}
	if !HasSAT(d.ID) {
		return ErrNoSMART
	}
	f, err := open(d)
	if err != nil {
		return err
	}
	defer f.Close()
	return (&sat.Device{Exec: sgExec(f)}).StartSelfTest(sub)
}

// USBReady: the kernel passes ATA commands to USB disks, nothing to install.
func (s *System) USBReady() error { return nil }

// USBSession runs fn with the disk as it is: on Linux the commands go
// through the kernel's driver, the disk is neither ejected nor unmounted.
func (s *System) USBSession(d *disk.Disk, _ func(string, ...any), fn func(*sat.Device) error) error {
	if !HasSAT(d.ID) {
		return ErrNoSMART
	}
	f, err := open(d)
	if err != nil {
		return err
	}
	defer f.Close()
	return fn(&sat.Device{Exec: sgExec(f)})
}

func (s *System) OpenRaw(d *disk.Disk) (cli.RawDevice, error) {
	f, err := os.OpenFile("/dev/"+d.ID, os.O_RDONLY|syscall.O_DIRECT, 0)
	if err != nil {
		return nil, err
	}
	return NewDirectFile(f, false), nil
}

// OpenRawWrite opens the disk exclusively: the kernel refuses while one of
// its file systems is still mounted.
func (s *System) OpenRawWrite(d *disk.Disk) (cli.RawWritable, error) {
	f, err := os.OpenFile("/dev/"+d.ID, os.O_RDWR|syscall.O_DIRECT|os.O_EXCL, 0)
	if errors.Is(err, syscall.EBUSY) {
		return nil, fmt.Errorf("%s is in use – a file system on it is still mounted: %w", d.ID, err)
	}
	if err != nil {
		return nil, err
	}
	return NewDirectFile(f, false), nil
}

func (s *System) CreateScratch(dir string) (cli.RawWritable, error) {
	var b [6]byte
	_, _ = rand.Read(b[:])
	name := filepath.Join(dir, ".smartdisk-bench-"+hex.EncodeToString(b[:]))
	flags := os.O_RDWR | os.O_CREATE | os.O_EXCL
	f, err := os.OpenFile(name, flags|syscall.O_DIRECT, 0o600)
	if errors.Is(err, syscall.EINVAL) { // the file system has no direct I/O (tmpfs): write through instead
		f, err = os.OpenFile(name, flags|syscall.O_DSYNC, 0o600)
	}
	if err != nil {
		return nil, err
	}
	return NewDirectFile(f, true), nil
}

func (s *System) Format(id string, spec disk.FormatSpec) error { return s.vols.Format(id, spec) }

func (s *System) DiskVolumes(_ context.Context, id string) ([]disk.Volume, error) {
	if !physical(id) {
		return nil, fmt.Errorf("%s: %w", id, ErrNotFound)
	}
	return s.Sys.Volumes(id, readMounts(s.Mountinfo), s.ByLabel), nil
}

func (s *System) Volumes() sat.Volumes { return s.vols }

func (s *System) Location(_ context.Context, dir string) (cli.Location, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return cli.Location{}, err
	}
	loc := cli.Location{Free: int64(min(st.Bavail*uint64(st.Bsize), math.MaxInt64))} //nolint:gosec // G115: block size is positive
	var fi syscall.Stat_t
	if err := syscall.Stat(dir, &fi); err != nil {
		return cli.Location{}, err
	}
	name := s.Sys.DevName(MajorMinor(uint64(fi.Dev))) //nolint:unconvert // Dev is uint32 on some architectures
	if name == "" {
		// btrfs and other file systems with anonymous device numbers: the
		// mount table names the device.
		abs, _ := filepath.Abs(dir)
		if m, ok := mountOf(abs, readMounts(s.Mountinfo)); ok && strings.HasPrefix(m.Source, "/dev/") {
			if real, err := filepath.EvalSymlinks(m.Source); err == nil {
				name = filepath.Base(real)
			}
		}
	}
	if name != "" {
		loc.Disks = s.Sys.HostDisks(name)
	}
	return loc, nil
}

func (s *System) Info() cli.SystemInfo {
	info := cli.SystemInfo{OS: "Linux", Kernel: readString("/proc/sys/kernel/osrelease")}
	if f, err := os.Open("/etc/os-release"); err == nil {
		if n := OSName(f); n != "" {
			info.OS = n
		}
		_ = f.Close() // read-only file
	}
	hw := strings.TrimSpace(readString("/sys/class/dmi/id/sys_vendor") + " " + readString("/sys/class/dmi/id/product_name"))
	if hw == "" {
		if b, err := os.ReadFile("/proc/device-tree/model"); err == nil {
			hw = string(bytes.TrimRight(b, "\x00\n"))
		}
	}
	if f, err := os.Open("/proc/cpuinfo"); err == nil {
		if cpu := CPUModel(f); cpu != "" {
			hw = strings.TrimPrefix(hw+" · "+cpu, " · ")
		}
		_ = f.Close() // read-only file
	}
	info.Hardware = hw
	info.Hostname, _ = os.Hostname()
	return info
}

func (s *System) Brew() string {
	if p, err := exec.LookPath("brew"); err == nil {
		return p
	}
	return ""
}

func (s *System) Components(db *drivedb.DB) []cli.Component {
	return Components(db, macos.SmartctlPath(), exec.LookPath, func(p string) string {
		b, _ := exec.CommandContext(context.Background(), p, "--version").Output()
		return string(b)
	})
}
