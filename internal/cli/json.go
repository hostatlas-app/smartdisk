// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/readtest"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/selftest"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// JSON mode (`--json`): machine-readable output for the macOS app and
// scripts, see internal/api. It never prompts: disks must be named (list and
// info default to all disks), and there are no upload questions. Errors are
// reported as {"type":"error"} events (streams) or {"error":…} documents,
// with the same exit codes as the terminal output.

// ProgressInterval throttles progress events of long-running commands.
var ProgressInterval = 250 * time.Millisecond

// hasJSONFlag reports whether --json / -json appears before "--".
func hasJSONFlag(args []string) bool {
	for _, a := range args {
		switch a {
		case "--":
			return false
		case "--json", "-json":
			return true
		}
	}
	return false
}

// dispatchJSON runs a command in JSON mode; ok is false for commands
// without one.
func (a *App) dispatchJSON(ctx context.Context, cmd string, args []string) (code int, ok bool) {
	switch cmd {
	case "list", "ls":
		return a.jsonList(ctx, args), true
	case "info":
		return a.jsonInfo(ctx, args), true
	case "usb":
		return a.jsonUSB(args), true
	case "test":
		return a.jsonTest(ctx, args), true
	case "selftest":
		return a.jsonSelftest(ctx, args), true
	case "rescue":
		return a.jsonRescue(ctx, args), true
	case "repair":
		return a.jsonRepair(ctx, args), true
	case "upload":
		return a.jsonUpload(ctx, args), true
	case "capacity":
		return a.jsonCapacity(ctx, args), true
	case "format":
		return a.jsonFormat(ctx, args), true
	case "wipe":
		return a.jsonWipe(ctx, args), true
	case "inspect":
		return a.jsonInspect(ctx, args), true
	case "bench":
		return a.jsonBench(ctx, args), true
	}
	return 0, false
}

// jsonReport is a disk's report with its capture: the complete report
// file (the upload format) when the drive reported SMART and an identity.
func (a *App) jsonReport(d *disk.Disk, s *smart.Data, readErr error) api.Report {
	r := api.NewReport(d, s, readErr, a.usbNote(d))
	if body, err := a.payload(d, s, nil); err == nil {
		r.Capture = string(body)
	}
	return r
}

type jsonError struct {
	Schema int    `json:"schema"`
	Error  string `json:"error"`
}

// docFail writes {"schema":1,"error":…} for the document commands.
func (a *App) docFail(err error, code int) int {
	_ = api.Write(a.Stdout, jsonError{api.Schema, err.Error()})
	return code
}

// streamFail ends an event stream with an error event.
func (a *App) streamFail(s *api.Stream, err error, code int) int {
	s.Emit(api.Event{Type: "error", Error: err.Error()})
	return code
}

// jsonFlags is a flag set that accepts --json (the flag that selected JSON mode).
func (a *App) jsonFlags(name string) *flag.FlagSet {
	fs := a.newFlags(name, "Usage: smartdisk "+name+" --json …")
	fs.Bool("json", true, "machine-readable output (see internal/api)")
	return fs
}

func (a *App) jsonList(ctx context.Context, args []string) int {
	fs := a.jsonFlags("list")
	if pos, err := parseInterspersed(fs, args); err != nil || len(pos) > 0 {
		return a.docFail(errors.New("usage: smartdisk list --json"), 2)
	}
	disks, err := a.Sys.ListDisks(ctx)
	if err != nil {
		return a.docFail(err, 1)
	}
	out := api.DiskList{Schema: api.Schema, Disks: []api.Disk{}}
	for _, d := range disks {
		ad := api.NewDisk(d, a.usbNote(d))
		if !d.Internal {
			vols := a.visibleVolumes(ctx, d)
			for _, v := range vols {
				ad.Volumes = append(ad.Volumes, api.Volume{ID: v.ID, Name: v.Name, MountPoint: v.MountPoint,
					Bytes: v.Bytes, System: v.System(), Backup: v.Backup})
			}
			ad.Bootable, ad.TimeMachine = disk.Important(vols)
		}
		out.Disks = append(out.Disks, ad)
	}
	_ = api.Write(a.Stdout, out)
	return 0
}

func (a *App) jsonInfo(ctx context.Context, args []string) int {
	fs := a.jsonFlags("info")
	ids, err := parseInterspersed(fs, args)
	if err != nil {
		return a.docFail(errors.New("usage: smartdisk info --json [<disk>…]"), 2)
	}
	var disks []*disk.Disk
	if len(ids) == 0 {
		disks, err = a.Sys.ListDisks(ctx)
	} else {
		for _, id := range ids {
			var d *disk.Disk
			if d, err = a.Sys.GetDisk(ctx, id); err != nil {
				break
			}
			disks = append(disks, d)
		}
	}
	if err != nil {
		return a.docFail(err, 1)
	}
	out := api.ReportList{Schema: api.Schema, Reports: []api.Report{}}
	worst := health.Unknown
	for _, d := range disks {
		s, serr := a.Sys.ReadSMART(ctx, d)
		r := a.jsonReport(d, s, serr)
		worst = max(worst, health.Evaluate(s).Level)
		out.Reports = append(out.Reports, r)
	}
	_ = api.Write(a.Stdout, out)
	return ExitCode(worst)
}

// streamDisk parses `<cmd> --json <disk>` and resolves the disk, or ends the
// stream with an error.
func (a *App) streamDisk(s *api.Stream, pos []string, cmd string) (*disk.Disk, int) {
	if len(pos) != 1 {
		return nil, a.streamFail(s, fmt.Errorf("usage: smartdisk %s --json <disk>", cmd), 2)
	}
	d, err := a.Sys.GetDisk(context.Background(), pos[0])
	if err != nil {
		return nil, a.streamFail(s, err, 1)
	}
	return d, 0
}

func (a *App) jsonUSB(args []string) int {
	s := api.NewStream(a.Stdout)
	fs := a.jsonFlags("usb")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return a.streamFail(s, errors.New("usage: smartdisk usb --json <disk>"), 2)
	}
	d, code := a.streamDisk(s, pos, "usb")
	if d == nil {
		return code
	}
	if d.USB == nil {
		return a.streamFail(s, fmt.Errorf("%s is not a USB disk", d.ID), 1)
	}
	data, err := a.readUSBStream(s, d)
	r := a.jsonReport(d, data, err)
	if err != nil && !data.HasSMART() {
		return a.streamFail(s, err, 1)
	}
	s.Emit(api.Event{Type: "result", Report: &r})
	return ExitCode(health.Evaluate(data).Level)
}

// readUSBStream is readUSB with its steps as events.
func (a *App) readUSBStream(s *api.Stream, d *disk.Disk) (*smart.Data, error) {
	if why := a.usbNote(d); why != "" {
		return nil, errors.New(why)
	}
	if !a.root() {
		return nil, errors.New("needs administrator rights to briefly detach the macOS driver")
	}
	step := func(format string, v ...any) { s.Emit(api.Event{Type: "step", Message: fmt.Sprintf(format, v...)}) }
	var data *smart.Data
	err := a.usbSession(d, step, func(dev *sat.Device) error {
		var err error
		data, err = a.readOverUSB(d, dev, step)
		return err
	})
	return data, err
}

func (a *App) jsonTest(ctx context.Context, args []string) int {
	s := api.NewStream(a.Stdout)
	fs := a.jsonFlags("test")
	def := readtest.Defaults
	samples := fs.Int("samples", def.Samples, "number of samples")
	chunk := fs.Int("chunk", def.ChunkMiB, "MiB per sample")
	seq := fs.Int("seq", def.SeqGiB, "GiB read sequentially at the start and the end")
	full := fs.Bool("full", false, "read the entire disk")
	slowMs := fs.Int("slow", int(def.Slow.Milliseconds()), "slow-read threshold in ms")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return a.streamFail(s, errors.New("usage: smartdisk test --json <disk> [-full] [-samples N] [-chunk MiB] [-seq GiB] [-slow ms]"), 2)
	}
	d, code := a.streamDisk(s, pos, "test")
	if d == nil {
		return code
	}
	cfg := readtest.Config{
		Size: d.Size, BlockSize: d.BlockSize, Full: *full, Samples: *samples, ChunkMiB: *chunk, SeqGiB: *seq,
		Slow: time.Duration(*slowMs) * time.Millisecond, SolidState: d.SolidState != nil && *d.SolidState,
	}
	if err := cfg.Validate(); err != nil {
		return a.streamFail(s, fmt.Errorf("invalid parameters: %w", err), 2)
	}
	if !a.root() {
		return a.streamFail(s, errors.New("the read test needs administrator rights for raw device access"), 1)
	}
	f, err := a.Sys.OpenRaw(d)
	if err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) {
			err = fmt.Errorf("%w – macOS needs Full Disk Access for raw access to this disk", err)
		}
		return a.streamFail(s, err, 1)
	}
	defer f.Close()

	var last time.Time
	res, err := readtest.Run(ctx, f, cfg, a.Now, func(e readtest.Event) {
		ev := api.Event{Type: "progress", Label: e.Label, Done: e.Done, Total: e.Total, BytesPerSecond: e.Rate,
			Sample: e.Sample, Samples: e.Samples, ReadErrors: e.Errors, SlowReads: e.Slow}
		force := false
		switch e.Phase {
		case readtest.PhaseSequential:
			ev.Phase = "sequential"
			force = e.Done == e.Total // a finished section is always reported
		case readtest.PhaseSamples:
			ev.Phase, ev.Percent, force = "samples", e.Position, true
		case readtest.PhaseFull:
			ev.Phase, ev.ETASeconds = "full", e.ETA.Seconds()
		}
		if e.Total > 0 && e.Phase != readtest.PhaseSamples {
			ev.Percent = float64(e.Done) * 100 / float64(e.Total)
		}
		if now := a.Now(); force || now.Sub(last) >= ProgressInterval {
			last = now
			s.Emit(ev)
		}
	})
	if err != nil {
		return a.streamFail(s, err, 2)
	}
	s.Emit(api.Event{Type: "result", ReadTest: api.NewReadTest(res)})
	switch {
	case res.Level == health.Bad:
		return 3
	case res.Interrupted:
		return 130
	}
	return 0
}

func (a *App) jsonSelftest(ctx context.Context, args []string) int {
	s := api.NewStream(a.Stdout)
	fs := a.jsonFlags("selftest")
	extended := fs.Bool("extended", false, "extended self-test")
	status := fs.Bool("status", false, "only report the state")
	abort := fs.Bool("abort", false, "abort a running self-test (USB disks)")
	wait := fs.Bool("wait", false, "wait for the extended test")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return a.streamFail(s, errors.New("usage: smartdisk selftest --json <disk> [-extended [-wait]] [-status] [-abort]"), 2)
	}
	d, code := a.streamDisk(s, pos, "selftest")
	if d == nil {
		return code
	}
	result := func(data *smart.Data, err error) int {
		r := a.jsonReport(d, data, err)
		s.Emit(api.Event{Type: "result", Report: &r})
		if !data.HasSMART() {
			return 1
		}
		if _, passed, oerr := selftest.Outcome(data); oerr == nil && passed != nil && !*passed {
			return 3
		}
		return 0
	}
	run := func(ops selftest.Ops) int {
		switch {
		case *status:
			data, err := ops.Read()
			return result(data, err)
		case *abort:
			if err := ops.Start(ata.SelfTestAbort); err != nil {
				return a.streamFail(s, err, 1)
			}
			s.Emit(api.Event{Type: "step", Message: "Self-test aborted"})
			data, err := ops.Read()
			return result(data, err)
		}
		plan, err := selftest.Prepare(ops, *extended)
		if err != nil {
			return a.streamFail(s, err, 1)
		}
		s.Emit(api.Event{Type: "step", Message: fmt.Sprintf("Starting the %s self-test (about %d min)", plan.Kind(), plan.Minutes)})
		if err := ops.Start(plan.Sub); err != nil {
			return a.streamFail(s, fmt.Errorf("starting the self-test: %w", err), 1)
		}
		if *extended && !*wait { // extended without -wait: runs in the background
			data, err := ops.Read()
			return result(data, err)
		}
		w := selftest.Waiter{Ops: ops, Poll: SelfTestPoll, Now: a.Now, Progress: func(done int, el time.Duration) {
			s.Emit(api.Event{Type: "progress", Phase: "selftest", Percent: float64(done), ETASeconds: 0})
		}}
		if d.USB == nil {
			w.Ops.Start = func(byte) error { return errKeepsRunning }
		}
		data, err := w.Wait(ctx, plan.Minutes)
		if err != nil {
			return a.streamFail(s, err, map[bool]int{true: 130, false: 1}[ctx.Err() != nil])
		}
		return result(data, nil)
	}

	if d.USB == nil {
		if *abort {
			return a.streamFail(s, errors.New("macOS offers no way to abort a self-test on internal drives"), 1)
		}
		return run(selftest.Ops{
			Read:  func() (*smart.Data, error) { return a.Sys.ReadSMART(ctx, d) },
			Start: func(sub byte) error { return a.Sys.StartSelfTest(d, sub) },
		})
	}
	if why := a.usbNote(d); why != "" {
		return a.streamFail(s, errors.New(why), 1)
	}
	if a.nvmeBridge(d) {
		return a.streamFail(s, errNVMeSelfTest, 1)
	}
	if !a.root() {
		return a.streamFail(s, errors.New("self-tests on USB disks need administrator rights"), 1)
	}
	code = 1
	step := func(format string, v ...any) { s.Emit(api.Event{Type: "step", Message: fmt.Sprintf(format, v...)}) }
	err = a.usbSession(d, step, func(dev *sat.Device) error {
		code = run(selftest.Ops{
			Read:  func() (*smart.Data, error) { return a.decodeUSB(dev.ReadSectors(a.drivedb(), func(string, ...any) {})) },
			Start: dev.StartSelfTest,
		})
		return nil
	})
	if err != nil {
		return a.streamFail(s, err, 1)
	}
	return code
}
