// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package cli

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/nvme"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/smart"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

// smart.Data.Source for SMART read over USB: ATA PASS-THROUGH (SAT
// bridges) or the NVMe pass-through of Realtek's USB-to-NVMe adapters.
const (
	SourceUSB     = "USB (ATA PASS-THROUGH)"
	SourceUSBNVMe = "USB (NVMe PASS-THROUGH)"
)

func (a *App) cmdList(ctx context.Context) int {
	disks, err := a.Sys.ListDisks(ctx)
	if err != nil {
		return a.fail(err)
	}
	a.out().DiskList(disks, false)
	return 0
}

// selectDisks resolves explicit IDs, or shows the picker (interactive) /
// returns all disks (non-interactive) when none are given.
func (a *App) selectDisks(ctx context.Context, ids []string, allowAll bool) ([]*disk.Disk, error) {
	if len(ids) == 0 {
		if a.Interactive {
			return a.pickDisks(ctx, allowAll)
		}
		return a.Sys.ListDisks(ctx)
	}
	var disks []*disk.Disk
	for _, id := range ids {
		d, err := a.Sys.GetDisk(ctx, id)
		if err != nil {
			return nil, err
		}
		disks = append(disks, d)
	}
	return disks, nil
}

// pickDisks lists all physical disks and asks the user to choose. With
// allowAll, an empty answer selects every disk and several numbers may be
// given separated by spaces or commas. Disk IDs (disk4) are accepted too.
func (a *App) pickDisks(ctx context.Context, allowAll bool) ([]*disk.Disk, error) {
	disks, err := a.Sys.ListDisks(ctx)
	if err != nil {
		return nil, err
	}
	if len(disks) == 0 {
		return nil, errors.New("no physical disks found")
	}
	a.println()
	a.out().DiskList(disks, true)
	a.println()

	prompt := fmt.Sprintf("Choose a disk [1-%d]", len(disks))
	if allowAll {
		prompt += ", several separated by spaces, Enter = all"
	}
	prompt += ", q = quit: "
	for {
		fmt.Fprint(a.Stdout, a.paint(term.Bold, prompt))
		line, err := a.readLine()
		if err != nil {
			a.println()
			return nil, errQuit
		}
		switch {
		case line == "q" || line == "Q":
			return nil, errQuit
		case line == "" && allowAll:
			a.println()
			return disks, nil
		case line == "":
			continue
		}
		chosen, perr := ParseChoice(line, disks)
		if perr != nil {
			a.println(a.paint(term.Yellow, "  "+perr.Error()))
			continue
		}
		if !allowAll && len(chosen) > 1 {
			a.println(a.paint(term.Yellow, "  Please choose a single disk."))
			continue
		}
		a.println()
		return chosen, nil
	}
}

// ParseChoice turns a picker answer ("1 3", "2,disk4", "disk4s2") into disks.
// Duplicates are removed; partitions select their whole disk.
func ParseChoice(line string, disks []*disk.Disk) ([]*disk.Disk, error) {
	var out []*disk.Disk
	seen := map[string]bool{}
	for _, tok := range strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == ',' || r == ';' }) {
		var d *disk.Disk
		if n, err := strconv.Atoi(tok); err == nil {
			if n < 1 || n > len(disks) {
				return nil, fmt.Errorf("there is no %d – please enter 1 to %d", n, len(disks))
			}
			d = disks[n-1]
		} else {
			id, err := disk.NormalizeID(tok)
			if err != nil {
				return nil, fmt.Errorf("%q is not valid – please enter a number from the list", tok)
			}
			whole := disk.WholeDisk(id)
			for _, x := range disks {
				if x.ID == whole {
					d = x
				}
			}
			if d == nil {
				return nil, fmt.Errorf("%s is not in the list", id)
			}
		}
		if !seen[d.ID] {
			seen[d.ID] = true
			out = append(out, d)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("please enter a number from the list")
	}
	return out, nil
}

// pick resolves at most one positional disk, or asks for one.
func (a *App) pickOne(ctx context.Context, pos []string) (*disk.Disk, error) {
	if len(pos) == 0 {
		chosen, err := a.pickDisks(ctx, false)
		if err != nil {
			return nil, err
		}
		return chosen[0], nil
	}
	return a.Sys.GetDisk(ctx, pos[0])
}

// usbNote explains why SMART cannot be read over USB for a disk, or "".
func (a *App) usbNote(d *disk.Disk) string {
	if d.USB == nil {
		return ""
	}
	return sat.Unsupported(d.USB, a.drivedb())
}

func (a *App) printReport(d *disk.Disk, s *smart.Data, err error) health.Result {
	return a.out().Report(report.Input{Disk: d, Data: s, Err: err, USBNote: a.usbNote(d)})
}

func (a *App) cmdInfo(ctx context.Context, ids []string) int {
	disks, err := a.selectDisks(ctx, ids, true)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		return a.fail(err)
	}
	worst := health.Unknown
	for _, d := range disks {
		s, serr := a.Sys.ReadSMART(ctx, d)
		h := a.printReport(d, s, serr)
		if d.USB != nil && !s.HasSMART() && a.Interactive {
			a.offerUSBSMART(ctx, d) // the USB run asks about the upload itself
		} else {
			a.offerUpload(ctx, d, s)
		}
		worst = max(worst, h.Level)
	}
	return ExitCode(worst)
}

// offerUSBSMART offers to read SMART of a USB disk right away. Without root
// it re-runs itself through sudo, so the user only has to enter the password.
func (a *App) offerUSBSMART(ctx context.Context, d *disk.Disk) {
	if why := a.usbNote(d); why != "" {
		a.println(a.paint(term.Dim, "  "+why+"."))
		a.println()
		return
	}
	if err := a.Sys.USBReady(); err != nil {
		a.println(a.paint(term.Dim, "  To read SMART over USB, install libusb first: smartdisk install libusb"))
		a.println()
		return
	}
	if !a.ask(a.paint(term.Bold, "Read SMART over USB now? The drive is briefly ejected. [Y/n] "), true) {
		a.println()
		return
	}
	a.println()
	if a.root() {
		a.cmdUSB(ctx, []string{d.ID})
		return
	}
	exe, err := a.Executable()
	if err != nil {
		a.errorln("Error:", err)
		return
	}
	// The child reports its own errors; its exit status is not ours.
	_ = a.Run("sudo", exe, "usb", d.ID)
}

// readUSB reads SMART over USB in its own session. Data comes back with the
// error when the drive could be identified but not fully read.
func (a *App) readUSB(d *disk.Disk) (*smart.Data, error) {
	if why := a.usbNote(d); why != "" {
		return nil, errors.New(why)
	}
	if !a.root() {
		return nil, errors.New("needs root privileges (sudo) to briefly detach the macOS driver")
	}
	var s *smart.Data
	err := a.Sys.USBSession(d, a.logf, func(dev *sat.Device) error {
		var err error
		s, err = a.readOverUSB(d, dev, a.logf)
		return err
	})
	return s, err
}

// nvmeBridge reports whether a USB disk is an SSD behind a Realtek
// USB-to-NVMe adapter.
func (a *App) nvmeBridge(d *disk.Disk) bool {
	if d.USB == nil {
		return false
	}
	b, ok := a.drivedb().LookupUSB(d.USB.VendorID, d.USB.ProductID)
	return ok && b.Realtek()
}

// readOverUSB reads SMART from a USB disk in a session, the NVMe way behind
// a USB-to-NVMe adapter and the ATA way otherwise.
func (a *App) readOverUSB(d *disk.Disk, dev *sat.Device, logf func(string, ...any)) (*smart.Data, error) {
	if a.nvmeBridge(d) {
		return decodeNVMe(dev.ReadNVMe(logf))
	}
	return a.decodeUSB(dev.ReadSectors(a.drivedb(), logf))
}

func decodeNVMe(identify, health []byte, err error) (*smart.Data, error) {
	if err != nil {
		return nil, err
	}
	s, err := nvme.Decode(identify, health)
	if err != nil {
		return nil, err
	}
	s.Source = SourceUSBNVMe
	return s, nil
}

func (a *App) decodeUSB(sec ata.Sectors, readErr error) (*smart.Data, error) {
	if sec.Identify == nil {
		return nil, readErr
	}
	s, err := ata.Decode(sec, a.drivedb())
	if err != nil {
		return nil, errors.Join(readErr, err)
	}
	s.Source = SourceUSB
	return s, readErr
}

// readDiskSMART reads SMART the OS way, or over USB when requested.
func (a *App) readDiskSMART(ctx context.Context, d *disk.Disk, viaUSB bool) (*smart.Data, error) {
	if d.USB == nil || !viaUSB {
		return a.Sys.ReadSMART(ctx, d)
	}
	return a.readUSB(d)
}

func (a *App) needRoot(what, cmd string) bool {
	if a.root() {
		return false
	}
	a.errorf("%s:\n  sudo %s %s\n", what, a.Prog, strings.TrimSpace(cmd))
	return true
}

// cmdUSB: `sudo smartdisk usb [disk]`
func (a *App) cmdUSB(ctx context.Context, args []string) int {
	if len(args) > 1 {
		a.errorln("Usage: sudo smartdisk usb [<disk>]")
		return 2
	}
	if a.needRoot("SMART over USB needs root privileges because the macOS driver is briefly detached", "usb "+strings.Join(args, " ")) {
		return 1
	}
	if len(args) == 0 && !a.Interactive {
		a.errorln("Usage: sudo smartdisk usb <disk>")
		return 2
	}
	d, err := a.pickOne(ctx, args)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		return a.fail(err)
	}
	if d.USB == nil {
		a.errorf("%s is not a USB disk – use: smartdisk info %s\n", d.ID, d.ID)
		return 1
	}
	t0 := a.Now()
	s, err := a.readUSB(d)
	a.logf("done in %.1f s", a.Now().Sub(t0).Seconds())
	a.errorln()
	h := a.printReport(d, s, err)
	a.offerUpload(ctx, d, s)
	if err != nil && !s.HasSMART() {
		a.errorln(a.paint(term.Yellow, "SMART over USB failed: "+err.Error()))
		return 1
	}
	return ExitCode(h.Level)
}

// elapsed renders a duration for progress lines.
func elapsed(d time.Duration) string { return term.Duration(d) }
