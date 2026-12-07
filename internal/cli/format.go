// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

const formatUsage = "Usage: smartdisk format <disk> [-fs exfat|apfs|hfs|fat32] [-name NAME] [-confirm <disk>] [-important]"

type formatFlags struct {
	fs, name, confirm *string
	important         *bool
}

func (a *App) formatFlagSet(json bool) (*formatFlags, func([]string) ([]string, error)) {
	fs := a.newFlags("format", formatUsage)
	if json {
		fs = a.jsonFlags("format")
	}
	f := &formatFlags{
		fs:        fs.String("fs", "exfat", "file system: exfat (Mac and Windows), apfs, hfs (Mac OS Extended) or fat32"),
		name:      fs.String("name", "Untitled", "name of the volume"),
		confirm:   fs.String("confirm", "", "the disk ID again, to confirm without a question"),
		important: fs.Bool("important", false, "erase it even though it starts a Mac or holds Time Machine backups"),
	}
	return f, func(args []string) ([]string, error) { return parseInterspersed(fs, args) }
}

// formatSpec checks the file system and the name.
func formatSpec(fsName, name string) (disk.FormatSpec, error) {
	f, err := disk.ParseFileSystem(fsName)
	if err != nil {
		return disk.FormatSpec{}, err
	}
	if err := f.CheckName(name); err != nil {
		return disk.FormatSpec{}, err
	}
	return disk.FormatSpec{FS: f, Name: name}, nil
}

// format unmounts nothing itself: diskutil does, and mounts the new volume.
func (a *App) format(d *disk.Disk, spec disk.FormatSpec) error {
	if err := a.Sys.Format(d.ID, spec); err != nil {
		return fmt.Errorf("%s could not be formatted: %w", d.ID, err)
	}
	return nil
}

// cmdFormat: `smartdisk format <disk>` – erases an external disk into one
// volume, like Disk Utility's Erase.
func (a *App) cmdFormat(ctx context.Context, args []string) int {
	f, parse := a.formatFlagSet(false)
	pos, err := parse(args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		a.errorln(formatUsage)
		return 2
	}
	spec, err := formatSpec(*f.fs, *f.name)
	if err != nil {
		return a.fail(err)
	}
	d, err := a.Sys.GetDisk(ctx, pos[0])
	if err != nil {
		return a.fail(err)
	}
	what := fmt.Sprintf("%s “%s” (%s)", spec.FS.Label(), spec.Name, spec.FS.Scheme())
	if *f.confirm == "" && a.Interactive {
		a.printf("%s %s · %s will be erased and formatted as %s.\n",
			a.paint(term.Bold, "Everything on"), d.ID, d.Model, what)
		var ok bool
		if *f.confirm, *f.important, ok = a.askErase(ctx, d); !ok {
			return 0
		}
	}
	if err := a.checkErasable(ctx, d, *f.confirm, *f.important, "formatting erases everything on"); err != nil {
		return a.fail(err)
	}
	a.logf("Formatting %s …", d.ID)
	if err := a.format(d, spec); err != nil {
		return a.fail(err)
	}
	a.println(a.paint(term.Green, "Formatted ") + d.ID + " as " + what + ".")
	return 0
}

func (a *App) jsonFormat(ctx context.Context, args []string) int {
	s := api.NewStream(a.Stdout)
	f, parse := a.formatFlagSet(true)
	pos, err := parse(args)
	if err != nil || len(pos) != 1 {
		return a.streamFail(s, errors.New("usage: smartdisk format --json <disk> -confirm <disk> [-fs …] [-name …]"), 2)
	}
	spec, err := formatSpec(*f.fs, *f.name)
	if err != nil {
		return a.streamFail(s, err, 2)
	}
	d, code := a.streamDisk(s, pos, "format")
	if d == nil {
		return code
	}
	if err := a.checkErasable(ctx, d, *f.confirm, *f.important, "formatting erases everything on"); err != nil {
		return a.streamFail(s, err, 1)
	}
	s.Emit(api.Event{Type: "step", Message: fmt.Sprintf("Formatting %s as %s …", d.ID, spec.FS.Label())})
	if err := a.format(d, spec); err != nil {
		return a.streamFail(s, err, 1)
	}
	s.Emit(api.Event{Type: "result", Format: &api.Format{FileSystem: string(spec.FS), Label: spec.FS.Label(),
		Name: spec.Name, Scheme: spec.FS.Scheme()}})
	return 0
}
