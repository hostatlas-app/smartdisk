// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package macos

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// System is the macOS implementation of cli.System.
type System struct {
	Disks *Disks
	DB    func() *drivedb.DB
}

var _ cli.System = (*System)(nil)

// NewSystem returns the real macOS system.
func NewSystem(db func() *drivedb.DB) *System {
	return &System{Disks: NewDisks(), DB: db}
}

func (s *System) ListDisks(ctx context.Context) ([]*disk.Disk, error) { return s.Disks.List(ctx) }

func (s *System) GetDisk(ctx context.Context, id string) (*disk.Disk, error) {
	return s.Disks.Get(ctx, id)
}

func (s *System) ReadSMART(ctx context.Context, d *disk.Disk) (*smart.Data, error) {
	r := Reader{Native: ReadNative, Smartctl: Smartctl{Path: SmartctlPath(), Run: Exec}, DB: s.DB()}
	return r.Read(ctx, d.ID)
}

func (s *System) StartSelfTest(d *disk.Disk, sub byte) error { return StartNativeSelfTest(d.ID, sub) }

func (s *System) USBReady() error { return loadLibusb() }

func (s *System) USBSession(d *disk.Disk, logf func(string, ...any), fn func(*sat.Device) error) error {
	h, err := OpenUSB(d.USB)
	if err != nil {
		return err
	}
	defer h.Close()
	return sat.Session(h, Volumes{Run: Exec}, d.ID, logf, fn)
}

func (s *System) OpenRaw(d *disk.Disk) (cli.RawDevice, error) {
	return os.OpenFile("/dev/r"+d.ID, os.O_RDONLY, 0)
}

func output(name string, args ...string) string {
	b, err := exec.CommandContext(context.Background(), name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func (s *System) Info() cli.SystemInfo {
	osv := runtime.GOOS
	if v := output("sw_vers", "-productVersion"); v != "" {
		osv = "macOS " + v
		if b := output("sw_vers", "-buildVersion"); b != "" {
			osv += " (" + b + ")"
		}
	}
	hw := output("sysctl", "-n", "hw.model")
	if cpu := output("sysctl", "-n", "machdep.cpu.brand_string"); cpu != "" {
		hw += " · " + cpu
	}
	host, _ := os.Hostname()
	return cli.SystemInfo{OS: osv, Kernel: output("uname", "-r"), Hardware: hw, Hostname: host}
}

func (s *System) Brew() string {
	if p, err := exec.LookPath("brew"); err == nil {
		return p
	}
	return FirstExisting(BrewLocations)
}

func (s *System) Components(db *drivedb.DB) []cli.Component {
	cs := []cli.Component{{Name: "IOKit SMART", Status: "built in", Detail: "NVMe and SATA – no extra software needed", OK: true}}

	if p := SmartctlPath(); p != "" {
		cs = append(cs, cli.Component{Name: "smartctl", Status: "installed", Detail: p + "  " + SmartctlVersion(output(p, "--version")) + "  (fallback)", OK: true})
	} else {
		cs = append(cs, cli.Component{Name: "smartctl", Status: "not installed", Detail: "optional – smartdisk install smartmontools"})
	}

	if db.Path != "" {
		detail := db.Path
		if f, err := os.Open(db.Path); err == nil {
			if v := DrivedbVersion(f); v != "" {
				detail += "  (" + v + ")"
			}
			_ = f.Close() // read-only file
		}
		cs = append(cs, cli.Component{Name: "Drive database", Status: fmt.Sprintf("%d models", db.Models()), Detail: detail, OK: true})
	} else {
		cs = append(cs, cli.Component{Name: "Drive database", Status: "built-in table only", Detail: "optional – smartdisk install smartmontools"})
	}

	if p := FirstExisting(LibusbCandidates(engineExecutable())); p != "" {
		detail := p
		if v := CellarVersion(p); v != "" {
			detail += "  (" + v + ")"
		}
		st := "installed"
		if err := loadLibusb(); err != nil {
			st = "not loadable: " + err.Error()
		}
		cs = append(cs, cli.Component{Name: "libusb", Status: st, Detail: detail, OK: st == "installed"})
	} else {
		cs = append(cs, cli.Component{Name: "libusb", Status: "not installed", Detail: "needed for `smartdisk usb` – smartdisk install libusb"})
	}

	if b := s.Brew(); b != "" {
		cs = append(cs, cli.Component{Name: "Homebrew", Status: "installed", Detail: b, OK: true})
	} else {
		cs = append(cs, cli.Component{Name: "Homebrew", Status: "not installed", Detail: "only needed for `smartdisk install` – see https://brew.sh"})
	}
	return cs
}
