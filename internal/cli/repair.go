// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/repair"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

const repairUsage = "Usage: sudo smartdisk repair <disk> [-range START:END]… [-confirm <disk>]"

// rangeFlags collects -range START:END (bytes), repeatable.
type rangeFlags []repair.Range

func (r *rangeFlags) String() string { return "" }

func (r *rangeFlags) Set(v string) error {
	a, b, ok := strings.Cut(v, ":")
	start, err1 := strconv.ParseInt(a, 10, 64)
	end, err2 := strconv.ParseInt(b, 10, 64)
	if !ok || err1 != nil || err2 != nil {
		return fmt.Errorf("%q is not START:END in bytes", v)
	}
	*r = append(*r, repair.Range{Start: start, End: end})
	return nil
}

// repairJob is a checked repair, ready to run.
type repairJob struct {
	disk *disk.Disk
	cfg  repair.Config
}

// prepareRepair checks everything before the disk is touched: the ranges,
// the confirmation and that the disk does not hold the running system.
func (a *App) prepareRepair(ctx context.Context, d *disk.Disk, ranges []repair.Range, confirm string) (*repairJob, error) {
	cfg := repair.Config{Size: d.Size, BlockSize: d.BlockSize, Ranges: ranges}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if confirm != d.ID {
		return nil, fmt.Errorf("a repair writes to %s – confirm it with -confirm %s", d.ID, d.ID)
	}
	loc, err := a.Sys.Location(ctx, "/")
	if err != nil {
		return nil, fmt.Errorf("finding the system disk: %w", err)
	}
	if slices.Contains(loc.Disks, d.ID) {
		return nil, fmt.Errorf("%s holds the running system – it cannot be repaired while macOS runs from it", d.ID)
	}
	return &repairJob{disk: d, cfg: cfg}, nil
}

// counters reads the drive's pending and reallocated sectors, the OS way.
func (a *App) counters(ctx context.Context, d *disk.Disk) (pending, reallocated *int64) {
	s, err := a.Sys.ReadSMART(ctx, d)
	if err != nil || !s.HasSMART() {
		return nil, nil
	}
	v := api.NewReport(d, s, nil, "").Values
	return v.Pending, v.Reallocated
}

// runRepair takes the disk from macOS, repairs it and hands it back.
func (a *App) runRepair(ctx context.Context, j *repairJob, step func(string), progress func(repair.Event)) (*repair.Result, error) {
	if err := a.refuseOwnDisk(ctx, j.disk); err != nil {
		return nil, err
	}
	vols := a.Sys.Volumes()
	step(fmt.Sprintf("Unmounting %s …", j.disk.ID))
	if err := vols.Unmount(j.disk.ID); err != nil {
		return nil, fmt.Errorf("%s could not be unmounted – quit the apps that use it and try again (%w)", j.disk.ID, err)
	}
	defer func() {
		step(fmt.Sprintf("Mounting %s again …", j.disk.ID))
		_ = vols.Mount(j.disk.ID)
	}()
	dev, err := a.Sys.OpenRawWrite(j.disk)
	if err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) {
			err = fmt.Errorf("%w – macOS needs Full Disk Access for raw access to this disk", err)
		}
		return nil, err
	}
	defer dev.Close()
	step(fmt.Sprintf("Checking %s …", j.disk.ID))
	return repair.Run(ctx, dev, j.cfg, a.Now, progress)
}

// repairVerdict rates the outcome.
func repairVerdict(res *repair.Result) (health.Level, string) {
	repaired, failed := res.Count(repair.Repaired), res.Count(repair.Failed)
	switch {
	case failed > 0:
		return health.Bad, fmt.Sprintf("%s still unreadable – the disk is failing; copy your data off and replace it", places(failed))
	case repaired > 0:
		return health.Caution, fmt.Sprintf("%s rewritten and readable again – watch the reallocated sectors; if they keep growing, replace the disk", places(repaired))
	case res.Interrupted:
		return health.Unknown, "stopped before the end – no unreadable sectors so far"
	}
	return health.Good, "no unreadable sectors found"
}

func places(n int) string {
	if n == 1 {
		return "1 place"
	}
	return fmt.Sprintf("%d places", n)
}

func repairExit(res *repair.Result, err error) int {
	switch {
	case res.Interrupted:
		return 130
	case err != nil:
		return 1
	case res.Count(repair.Failed) > 0:
		return 3
	}
	return 0
}

var outcomeNames = map[repair.Outcome]string{repair.Repaired: "repaired", repair.Failed: "unrepaired", repair.Readable: "weak"}

// newRepair builds the JSON result.
func newRepair(res *repair.Result, runErr error, pb, pa, rb, ra *int64) *api.Repair {
	level, verdict := repairVerdict(res)
	r := &api.Repair{
		CheckedBytes: res.Checked, TotalBytes: res.Total, Repaired: res.Count(repair.Repaired),
		Unrepaired: res.Count(repair.Failed), Weak: res.Count(repair.Readable), Spots: []api.RepairSpot{},
		SpotsTotal: len(res.Spots), PendingBefore: pb, PendingAfter: pa, ReallocatedBefore: rb, ReallocatedAfter: ra,
		DurationSeconds: res.Elapsed.Seconds(), Interrupted: res.Interrupted, Level: level.String(), Verdict: verdict,
	}
	if runErr != nil && !res.Interrupted {
		r.Error = runErr.Error()
	}
	for i, s := range res.Spots {
		if i == api.MaxBadAreas {
			break
		}
		spot := api.RepairSpot{Offset: s.Offset, Bytes: repair.Unit, Outcome: outcomeNames[s.Outcome], Zeroed: s.Unread}
		if s.WriteErr != nil {
			spot.Error = s.WriteErr.Error()
		}
		r.Spots = append(r.Spots, spot)
	}
	return r
}

func (a *App) cmdRepair(ctx context.Context, args []string) int {
	fs := a.newFlags("repair", repairUsage)
	var ranges rangeFlags
	fs.Var(&ranges, "range", "check only START:END (bytes); repeatable; default the whole disk")
	confirm := fs.String("confirm", "", "the disk ID again, to confirm without a question")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 {
		fs.Usage()
		return 2
	}
	if a.needRoot("The repair needs root privileges for raw device access", "repair "+strings.Join(args, " ")) {
		return 1
	}
	d, err := a.Sys.GetDisk(ctx, pos[0])
	if err != nil {
		return a.fail(err)
	}

	p := a.out()
	p.Header(fmt.Sprintf("Repair %s · %s · %s", d.ID, d.Model, term.Bytes(float64(d.Size))))
	a.println("  SmartDisk reads the disk and rewrites only the sectors that cannot be read, so the")
	a.println("  drive replaces them with spares. " + a.paint(term.Bold, "What was stored in those sectors is lost") + " –")
	a.println("  it could not be read anyway. Readable data is never changed. Copy important data")
	a.println("  off first: a disk with unreadable sectors may fail completely.")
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
	j, err := a.prepareRepair(ctx, d, ranges, *confirm)
	if err != nil {
		return a.fail(err)
	}
	pb, rb := a.counters(ctx, d)
	pr := &progress{a: a}
	res, err := a.runRepair(ctx, j, func(s string) { pr.clear(); a.logf("%s", s) }, func(e repair.Event) {
		eta := ""
		if e.ETA > 0 {
			eta = "  remaining ≈ " + elapsed(e.ETA)
		}
		pr.show(false, "  %5.1f %%  %s  rewritten: %d  still unreadable: %d%s",
			float64(e.Done)*100/float64(e.Total), term.MBps(e.Rate), e.Repaired, e.Failed, eta)
	})
	pr.clear()
	if res == nil {
		return a.fail(err)
	}
	if err != nil && !res.Interrupted {
		a.errorln("Error:", err)
	}
	pa, ra := a.counters(ctx, d)
	if res.Interrupted {
		a.println(a.paint(term.Yellow, "  Stopped."))
	}
	p.Row("Checked", fmt.Sprintf("%s of %s in %s", bytesText(res.Checked), bytesText(res.Total), term.Duration(res.Elapsed)))
	p.Row("Rewritten", fmt.Sprint(res.Count(repair.Repaired)))
	p.Row("Still unreadable", fmt.Sprint(res.Count(repair.Failed)))
	if n := res.Count(repair.Readable); n > 0 {
		p.Row("Weak, left alone", fmt.Sprintf("%d (failed once, then read)", n))
	}
	for i, s := range res.Spots {
		if i == 10 {
			p.Continue(fmt.Sprintf("… and %d more", len(res.Spots)-10))
			break
		}
		line := fmt.Sprintf("at %s (byte %s): %s", bytesText(s.Offset), term.Thousands(s.Offset), outcomeNames[s.Outcome])
		if s.WriteErr != nil {
			line += " – write failed: " + s.WriteErr.Error()
		}
		p.Continue(line)
	}
	if pb != nil && pa != nil {
		p.Row("Pending sectors", fmt.Sprintf("%d → %d", *pb, *pa))
	}
	if rb != nil && ra != nil {
		p.Row("Reallocated", fmt.Sprintf("%d → %d", *rb, *ra))
	}
	level, verdict := repairVerdict(res)
	p.Row("Result", a.paint(term.Bold+report.LevelCode(level), "● "+level.String())+"  "+verdict)
	a.println()
	return repairExit(res, err)
}

func (a *App) jsonRepair(ctx context.Context, args []string) int {
	s := api.NewStream(a.Stdout)
	fs := a.jsonFlags("repair")
	var ranges rangeFlags
	fs.Var(&ranges, "range", "")
	confirm := fs.String("confirm", "", "")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 1 {
		return a.streamFail(s, errors.New("usage: smartdisk repair --json <disk> -confirm <disk> [-range START:END]…"), 2)
	}
	d, code := a.streamDisk(s, pos, "repair")
	if d == nil {
		return code
	}
	if !a.root() {
		return a.streamFail(s, errors.New("the repair needs administrator rights for raw device access"), 1)
	}
	j, err := a.prepareRepair(ctx, d, ranges, *confirm)
	if err != nil {
		return a.streamFail(s, err, 1)
	}
	pb, rb := a.counters(ctx, d)
	res, err := a.runRepair(ctx, j, func(msg string) { s.Emit(api.Event{Type: "step", Message: msg}) },
		a.throttled(func(e repair.Event) {
			s.Emit(api.Event{Type: "progress", Phase: "repair", Done: e.Done, Total: e.Total,
				Percent: float64(e.Done) * 100 / float64(e.Total), BytesPerSecond: e.Rate, ETASeconds: e.ETA.Seconds(),
				Repaired: e.Repaired, Unrepaired: e.Failed})
		}))
	if res == nil {
		return a.streamFail(s, err, 1)
	}
	pa, ra := a.counters(ctx, d)
	s.Emit(api.Event{Type: "result", Repair: newRepair(res, err, pb, pa, rb, ra)})
	return repairExit(res, err)
}

// throttled passes on at most one event per ProgressInterval, and the last.
func (a *App) throttled(f func(repair.Event)) func(repair.Event) {
	at := a.Now().Add(-ProgressInterval)
	return func(e repair.Event) {
		if now := a.Now(); now.Sub(at) >= ProgressInterval || e.Done == e.Total {
			at = now
			f(e)
		}
	}
}
