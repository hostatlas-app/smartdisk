// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/term"
	"github.com/hostatlas-app/smartdisk/internal/watch"
)

// reading is one disk read for check and watch.
type reading struct {
	disk   *disk.Disk
	report api.Report
	level  health.Level
	err    error // SMART could not be read
}

// name is the drive's model, or the OS's name for the disk.
func (r reading) name() string {
	if r.report.Model != "" {
		return r.report.Model
	}
	return r.disk.Model
}

// key identifies the drive across reconnects: its drive ID, else the disk.
func (r reading) key() string {
	if r.report.DriveID != "" {
		return r.report.DriveID
	}
	return r.disk.ID
}

// readAll reads the chosen disks, or all; with viaUSB, USB disks that
// support it are read over USB.
func (a *App) readAll(ctx context.Context, ids []string, viaUSB bool) ([]reading, error) {
	var disks []*disk.Disk
	if len(ids) == 0 {
		all, err := a.Sys.ListDisks(ctx)
		if err != nil {
			return nil, err
		}
		disks = all
	} else {
		for _, id := range ids {
			d, err := a.Sys.GetDisk(ctx, id)
			if err != nil {
				return nil, err
			}
			disks = append(disks, d)
		}
	}
	out := make([]reading, 0, len(disks))
	for _, d := range disks {
		s, err := a.readDiskSMART(ctx, d, viaUSB && d.USB != nil && a.usbNote(d) == "")
		h := health.Evaluate(s)
		if !s.HasSMART() && err == nil {
			err = errors.New("no SMART data")
		}
		out = append(out, reading{disk: d, report: api.NewReport(d, s, err, a.usbNote(d)), level: h.Level, err: err})
	}
	return out, nil
}

func (a *App) levelText(l health.Level) string {
	code := map[health.Level]string{health.Good: term.Green, health.Caution: term.Yellow, health.Bad: term.Red}[l]
	if code == "" {
		return a.paint(term.Dim, l.String())
	}
	return a.paint(code, l.String())
}

// cmdCheck: `smartdisk check [<disk>…] [-usb] [-q]` – one line per disk and
// the worst rating as exit code, for scripts and cron.
func (a *App) cmdCheck(ctx context.Context, args []string) int {
	const usage = "Usage: smartdisk check [<disk>…] [-usb] [-q]"
	fs := a.newFlags("check", usage)
	viaUSB := fs.Bool("usb", false, "read USB disks over USB (needs sudo; briefly ejects them)")
	quiet := fs.Bool("q", false, "print only disks that are not GOOD")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if *viaUSB && a.needRoot("Reading SMART over USB needs root privileges", "check -usb "+strings.Join(pos, " ")) {
		return 1
	}
	readings, err := a.readAll(ctx, pos, *viaUSB)
	if err != nil {
		return a.fail(err)
	}
	worst := health.Unknown
	for _, r := range readings {
		worst = max(worst, r.level)
		if *quiet && r.level <= health.Good {
			continue
		}
		a.printReading(r)
	}
	return ExitCode(worst)
}

// printReading prints "disk0  APPLE SSD  GOOD  34 °C" and why it is not GOOD.
func (a *App) printReading(r reading) {
	line := term.Pad(r.disk.ID, 8) + " " + term.Pad(r.name(), 28) + " " + term.Pad(a.levelText(r.level), 7)
	if t := r.report.Values.TemperatureC; t != nil {
		line += fmt.Sprintf("  %d °C", *t)
	}
	if r.err != nil {
		line += a.paint(term.Dim, "  "+r.err.Error())
	}
	a.println(line)
	if r.level > health.Good {
		for _, why := range r.report.Health.Reasons {
			a.println("         " + why)
		}
	}
}

// cmdWatch: `smartdisk watch [<disk>…] [-every 30m] [-usb] [-exec cmd]` –
// reads the disks again and again and reports what got worse.
func (a *App) cmdWatch(ctx context.Context, args []string) int {
	const usage = "Usage: smartdisk watch [<disk>…] [-every 30m] [-usb] [-exec command]"
	fs := a.newFlags("watch", usage)
	every := fs.Duration("every", 30*time.Minute, "time between checks (at least 1m)")
	viaUSB := fs.Bool("usb", false, "read USB disks over USB (needs sudo; briefly ejects them)")
	command := fs.String("exec", "", `run this with sh for each disk that got worse: $1 disk, $2 name, $3 what changed`)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if *every < time.Minute {
		a.errorln("-every must be at least 1m")
		return 2
	}
	if *viaUSB && a.needRoot("Reading SMART over USB needs root privileges", "watch -usb "+strings.Join(pos, " ")) {
		return 1
	}
	last := map[string]watch.Snapshot{}
	failing := map[string]bool{}
	for round := 0; ; round++ {
		readings, err := a.readAll(ctx, pos, *viaUSB)
		if ctx.Err() != nil {
			return 130
		}
		stamp := a.Now().Format("2006-01-02 15:04")
		if err != nil {
			a.errorf("%s  %v\n", stamp, err)
		}
		for _, r := range readings {
			if round == 0 {
				a.printf("%s  ", stamp)
				a.printReading(r)
			}
			// Failures go by disk: an unreadable drive has no drive ID.
			if r.err != nil {
				if !failing[r.disk.ID] && round > 0 {
					a.printf("%s  %s %s can no longer be read: %v\n", stamp, r.disk.ID, r.name(), r.err)
				}
				failing[r.disk.ID] = true
				continue
			}
			if failing[r.disk.ID] && round > 0 {
				a.printf("%s  %s %s can be read again\n", stamp, r.disk.ID, r.name())
			}
			delete(failing, r.disk.ID)
			now := watch.Take(r.report, r.level)
			if old, ok := last[r.key()]; ok {
				if changes := watch.Compare(old, now); len(changes) > 0 {
					a.alert(stamp, r, strings.Join(changes, ", "), *command)
				}
			}
			last[r.key()] = now
		}
		if round == 0 {
			a.println(a.paint(term.Dim, fmt.Sprintf("Watching – next check in %s, Ctrl-C ends.", term.Duration(*every))))
		}
		if err := a.wait(ctx, *every); err != nil {
			return 130
		}
	}
}

// alert reports a disk that got worse, and runs the -exec command for it.
func (a *App) alert(stamp string, r reading, what, command string) {
	a.printf("%s  %s %s got worse: %s\n", stamp, r.disk.ID, a.paint(term.Bold, r.name()), a.paint(term.Yellow, what))
	if command == "" {
		return
	}
	if err := a.Run("/bin/sh", "-c", command, "smartdisk", r.disk.ID, r.name(), what); err != nil {
		a.errorf("%s  -exec failed: %v\n", stamp, err)
	}
}

// wait sleeps for d, or until ctx ends.
func (a *App) wait(ctx context.Context, d time.Duration) error {
	if a.Wait != nil {
		return a.Wait(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
