// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/disk"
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
func importance(vols []disk.Volume) string {
	for _, v := range vols {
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
	if confirm != d.ID {
		return fmt.Errorf("%s %s – confirm it with -confirm %s", what, d.ID, d.ID)
	}
	if why := importance(a.visibleVolumes(ctx, d)); why != "" && !important {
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
	why := importance(vols)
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
