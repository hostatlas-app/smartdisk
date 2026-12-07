// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

// Everything that erases a whole disk – format, capacity, wipe – goes
// through checkErasable, and in a terminal through askErase first.

// visibleVolumes are the volumes a person would recognize on a disk.
func (a *App) visibleVolumes(ctx context.Context, d *disk.Disk) []disk.Volume {
	vols, err := a.Sys.DiskVolumes(ctx, d.ID)
	if err != nil {
		return nil
	}
	var out []disk.Volume
	for _, v := range vols {
		if v.Visible() {
			out = append(out, v)
		}
	}
	return out
}

// importance says why a disk needs a second confirmation, or "".
func (a *App) importance(vols []disk.Volume) string {
	for _, v := range vols {
		if v.System() && a.linux() {
			return fmt.Sprintf("holds the Linux system (“%s”)", v.Name)
		}
		if v.System() {
			return fmt.Sprintf("starts a Mac (macOS on “%s”)", v.Name)
		}
	}
	for _, v := range vols {
		if v.Backup {
			return fmt.Sprintf("holds Time Machine backups (“%s”)", v.Name)
		}
	}
	return ""
}

// refuseOwnDisk refuses taking a disk from macOS that SmartDisk itself runs
// from: when its volume goes away, macOS stops SmartDisk on the spot – in
// the middle of whatever it was doing to the disk.
func (a *App) refuseOwnDisk(ctx context.Context, d *disk.Disk) error {
	if !slices.Contains(a.ownDisks(ctx), d.ID) {
		return nil
	}
	return fmt.Errorf("SmartDisk itself runs from %s – it cannot take that disk from macOS while it runs. "+
		"Start SmartDisk from another disk to do this", d.ID)
}

// ownDisks are the physical disks SmartDisk's own executable lies on – none
// when that cannot be found out, so nothing is refused for it.
func (a *App) ownDisks(ctx context.Context) []string {
	exe, err := a.Executable()
	if err != nil {
		return nil
	}
	if loc, err := a.Sys.Location(ctx, filepath.Dir(exe)); err == nil {
		return loc.Disks
	}
	return nil
}

// usbSession is Sys.USBSession for a disk SmartDisk does not run from.
func (a *App) usbSession(d *disk.Disk, logf func(string, ...any), fn func(*sat.Device) error) error {
	if err := a.refuseOwnDisk(context.Background(), d); err != nil {
		return err
	}
	return a.Sys.USBSession(d, logf, fn)
}

// checkErasable refuses what must never be erased: internal disks and the
// disk of the running system. It wants the disk ID, and for a disk that
// starts a Mac or holds Time Machine backups also -important; what says
// what is done ("formatting erases everything on").
func (a *App) checkErasable(ctx context.Context, d *disk.Disk, confirm string, important bool, what string) error {
	if d.Internal {
		return fmt.Errorf("%s is an internal disk – only USB sticks, memory cards and external disks can be erased here", d.ID)
	}
	loc, err := a.Sys.Location(ctx, "/")
	if err != nil {
		return fmt.Errorf("finding the system disk: %w", err)
	}
	if slices.Contains(loc.Disks, d.ID) {
		return fmt.Errorf("%s holds the running system", d.ID)
	}
	if err := a.refuseOwnDisk(ctx, d); err != nil {
		return err
	}
	if confirm != d.ID {
		return fmt.Errorf("%s %s – confirm it with -confirm %s", what, d.ID, d.ID)
	}
	if why := a.importance(a.visibleVolumes(ctx, d)); why != "" && !important {
		return fmt.Errorf("%s %s – add -important to erase it anyway", d.ID, why)
	}
	return nil
}

// askErase lists what is lost and asks for the disk ID – and for a disk that
// starts a Mac or holds backups, once more for a volume's name.
func (a *App) askErase(ctx context.Context, d *disk.Disk) (confirm string, important, ok bool) {
	vols := a.visibleVolumes(ctx, d)
	if len(vols) > 0 {
		a.println("  On it now:")
		for _, v := range vols {
			line := "    • " + v.Name
			if v.Bytes > 0 {
				line += "  (" + bytesText(v.Bytes) + ")"
			}
			a.println(line)
		}
		a.println()
	}
	fmt.Fprint(a.Stdout, a.paint(term.Bold, fmt.Sprintf("Type %s to erase it: ", d.ID)))
	line, err := a.readLine()
	if err != nil || line != d.ID {
		a.println("Nothing was changed.")
		return "", false, false
	}
	why := a.importance(vols)
	if why == "" {
		a.println()
		return line, false, true
	}
	name := ""
	for _, v := range vols {
		if v.System() || v.Backup {
			name = v.Name
			break
		}
	}
	a.println()
	a.println(a.paint(term.Yellow, fmt.Sprintf("  Careful: %s %s.", d.ID, why)))
	fmt.Fprint(a.Stdout, a.paint(term.Bold, fmt.Sprintf("Type “%s” to erase it anyway: ", name)))
	again, err := a.readLine()
	if err != nil || strings.TrimSpace(again) != name {
		a.println("Nothing was changed.")
		return "", false, false
	}
	a.println()
	return line, true, true
}
