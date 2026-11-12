// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/capacity"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

const capacityUsage = "Usage: sudo smartdisk capacity <disk> [-confirm <disk>] [-no-format]"

// checkErasable refuses what must never be erased: internal disks and the
// disk of the running system. Then it wants the disk ID; what says what
// is done ("the capacity test erases everything on").
func (a *App) checkErasable(ctx context.Context, d *disk.Disk, confirm, what string) error {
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
	return nil
}

// runCapacity takes the disk from macOS, tests it and formats what is
// usable. It reports whether it formatted, and a format error separately:
// the test result stands either way.
func (a *App) runCapacity(ctx context.Context, d *disk.Disk, format bool, step func(string),
	progress func(capacity.Event)) (res *capacity.Result, formatted bool, formatErr, err error) {
	step(fmt.Sprintf("Unmounting %s …", d.ID))
	if err := a.Sys.Volumes().Unmount(d.ID); err != nil {
		return nil, false, nil, fmt.Errorf("%s could not be unmounted – quit the apps that use it and try again (%w)", d.ID, err)
	}
	dev, err := a.Sys.OpenRawWrite(d)
	if err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) {
			err = fmt.Errorf("%w – macOS needs Full Disk Access for raw access to this disk", err)
		}
		_ = a.Sys.Volumes().Mount(d.ID)
		return nil, false, nil, err
	}
	step(fmt.Sprintf("Writing %s …", d.ID))
	res, err = capacity.Run(ctx, dev, capacity.Config{Size: d.Size}, a.Now, progress)
	_ = dev.Close()
	if res == nil || res.Interrupted || !format {
		return res, false, nil, err
	}
	usable := res.Usable()
	if usable == 0 {
		return res, false, nil, err
	}
	size := int64(0)
	if usable < d.Size&^(1<<20-1) {
		size = usable
		step(fmt.Sprintf("Formatting the first %s of %s as exFAT …", bytesText(usable), d.ID))
	} else {
		step(fmt.Sprintf("Formatting %s as exFAT …", d.ID))
	}
	if ferr := a.Sys.Format(d.ID, disk.FormatSpec{FS: disk.ExFAT, Name: "Untitled", Size: size}); ferr != nil {
		return res, false, ferr, err
	}
	return res, true, nil, err
}

func capacityExit(res *capacity.Result) int {
	switch {
	case res.Interrupted:
		return 130
	case res.Good < res.Size:
		return 3
	}
	return 0
}

func (a *App) cmdCapacity(ctx context.Context, args []string) int {
	fs := a.newFlags("capacity", capacityUsage)
	confirm := fs.String("confirm", "", "the disk ID again, to confirm without a question")
	noFormat := fs.Bool("no-format", false, "leave the disk empty instead of formatting it as exFAT")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fs.Usage()
		return 2
	}
	if a.needRoot("The capacity test needs root privileges for raw device access", "capacity "+strings.Join(args, " ")) {
		return 1
	}
	d, err := a.Sys.GetDisk(ctx, pos[0])
	if err != nil {
		return a.fail(err)
	}
	p := a.out()
	p.Header(fmt.Sprintf("Capacity test %s · %s · %s", d.ID, d.Model, term.Bytes(float64(d.Size))))
	a.println("  SmartDisk writes every sector of the disk and reads it back, to find out how much it")
	a.println("  really stores – counterfeit sticks and cards report more than they have.")
	a.println("  " + a.paint(term.Bold, "Everything on "+d.ID+" is erased.") + " Afterwards it is formatted as exFAT – a counterfeit")
	a.println("  one only as far as it really stores.")
	a.println()
	if *confirm == "" && a.Interactive {
		fmt.Fprint(a.Stdout, a.paint(term.Bold, fmt.Sprintf("Type %s to start: ", d.ID)))
		line, err := a.readLine()
		if err != nil || line != d.ID {
			a.println("Nothing was changed.")
			return 0
		}
		*confirm = line
		a.println()
	}
	if err := a.checkErasable(ctx, d, *confirm, "the capacity test erases everything on"); err != nil {
		return a.fail(err)
	}
	pr := &progress{a: a}
	res, formatted, formatErr, err := a.runCapacity(ctx, d, !*noFormat, func(s string) { pr.clear(); a.logf("%s", s) },
		func(e capacity.Event) {
			eta := ""
			if e.ETA > 0 {
				eta = "  remaining ≈ " + elapsed(e.ETA)
			}
			pr.show(false, "  %-6s %5.1f %%  %s  problems: %s%s", e.Phase, float64(e.Done)*100/float64(e.Total),
				term.MBps(e.Rate), bytesText(e.Bad), eta)
		})
	pr.clear()
	if res == nil {
		return a.fail(err)
	}
	if res.Interrupted {
		a.println(a.paint(term.Yellow, "  Stopped – the disk has no file system now. Run the test again or format it in Disk Utility."))
	}
	p.Row("Reported size", bytesText(res.Size))
	p.Row("Really stores", bytesText(res.Good))
	if res.Overwritten > 0 {
		p.Row("Overwritten", fmt.Sprintf("%s – writes wrapped around after %s", bytesText(res.Overwritten), bytesText(res.Wrap)))
	}
	if res.Lost > 0 {
		p.Row("Lost", bytesText(res.Lost))
	}
	if res.FirstBad >= 0 {
		p.Row("First problem", fmt.Sprintf("at %s (byte %s)", bytesText(res.FirstBad), term.Thousands(res.FirstBad)))
	}
	p.Row("Took", term.Duration(res.Elapsed))
	switch {
	case formatted && res.Usable() < res.Size&^(1<<20-1):
		p.Row("Formatted", fmt.Sprintf("exFAT \"Untitled\", the first %s – the rest stays unused", bytesText(res.Usable())))
	case formatted:
		p.Row("Formatted", "exFAT \"Untitled\"")
	case formatErr != nil:
		p.Row("Formatted", a.paint(term.Yellow, "failed – "+formatErr.Error()))
	}
	level, verdict := res.Verdict(bytesText)
	p.Row("Result", a.paint(term.Bold+report.LevelCode(level), "● "+level.String())+"  "+verdict)
	a.println(a.paint(term.Dim, "  Documented by SmartDisk: what the disk returned when its sectors were read back."))
	a.println()
	return capacityExit(res)
}

// newCapacity builds the JSON result.
func newCapacity(res *capacity.Result, formatted bool, formatErr error) *api.Capacity {
	level, verdict := res.Verdict(bytesText)
	c := &api.Capacity{
		SizeBytes: res.Size, GoodBytes: res.Good, UsableBytes: res.Usable(), OverwrittenBytes: res.Overwritten,
		LostBytes: res.Lost, UncheckedBytes: res.Unchecked, WrapBytes: res.Wrap, WriteFailures: res.WriteFails,
		DurationSeconds: res.Elapsed.Seconds(), Interrupted: res.Interrupted, Formatted: formatted,
		Map: string(res.Map), Level: level.String(), Verdict: verdict,
	}
	if res.FirstBad >= 0 {
		c.FirstBad = &res.FirstBad
	}
	if formatErr != nil {
		c.FormatError = formatErr.Error()
	}
	return c
}

func (a *App) jsonCapacity(ctx context.Context, args []string) int {
	s := api.NewStream(a.Stdout)
	fs := a.jsonFlags("capacity")
	confirm := fs.String("confirm", "", "")
	noFormat := fs.Bool("no-format", false, "")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 1 {
		return a.streamFail(s, errors.New("usage: smartdisk capacity --json <disk> -confirm <disk> [-no-format]"), 2)
	}
	d, code := a.streamDisk(s, pos, "capacity")
	if d == nil {
		return code
	}
	if !a.root() {
		return a.streamFail(s, errors.New("the capacity test needs administrator rights for raw device access"), 1)
	}
	if err := a.checkErasable(ctx, d, *confirm, "the capacity test erases everything on"); err != nil {
		return a.streamFail(s, err, 1)
	}
	at := a.Now().Add(-ProgressInterval)
	lastPhase := capacity.Phase(-1)
	res, formatted, formatErr, err := a.runCapacity(ctx, d, !*noFormat, func(msg string) { s.Emit(api.Event{Type: "step", Message: msg}) },
		func(e capacity.Event) {
			// A new phase and the end are always reported, the rest at most every ProgressInterval.
			if now := a.Now(); e.Phase != lastPhase || e.Done == e.Total || now.Sub(at) >= ProgressInterval {
				at, lastPhase = now, e.Phase
				overall := e.Done
				if e.Phase == capacity.PhaseVerify {
					overall += e.Total
				}
				s.Emit(api.Event{Type: "progress", Phase: e.Phase.String(), Done: e.Done, Total: e.Total,
					Percent: float64(overall) * 50 / float64(e.Total), BytesPerSecond: e.Rate, ETASeconds: e.ETA.Seconds(),
					BadBytes: e.Bad, Map: string(e.Cells)})
			}
		})
	if res == nil {
		return a.streamFail(s, err, 1)
	}
	s.Emit(api.Event{Type: "result", Capacity: newCapacity(res, formatted, formatErr)})
	return capacityExit(res)
}
