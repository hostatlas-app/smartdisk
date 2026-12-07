// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/driveid"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/inspect"
	"github.com/hostatlas-app/smartdisk/internal/readtest"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/selftest"
	"github.com/hostatlas-app/smartdisk/internal/smart"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

const inspectUsage = "Usage: sudo smartdisk inspect <disk> [-no-selftest] [-no-cloud]"

// inspectOptions are the parts of an inspection that can be left out.
type inspectOptions struct {
	selfTest, cloud bool
}

// The stages of an inspection, sent with its steps in JSON mode.
const (
	stageSurface  = "surface"
	stageSMART    = "smart"
	stageSelfTest = "selftest"
	stageHistory  = "history"
)

// inspectHooks report the progress of an inspection.
type inspectHooks struct {
	step     func(stage, message string)
	read     func(readtest.Event)
	selfTest func(done int, elapsed time.Duration)
}

// inspection is everything an inspection found.
type inspection struct {
	data        *smart.Data
	readErr     error
	read        *readtest.Result
	history     *cloud.History
	result      inspect.Result
	interrupted bool
}

// runInspect checks a used drive: the surface first (macOS still has the
// disk), then SMART and the drive's short self-test (over USB the disk is
// taken from macOS for that), then the drive's history in the cloud.
// Nothing is written to the disk.
func (a *App) runInspect(ctx context.Context, d *disk.Disk, opt inspectOptions, h inspectHooks) *inspection {
	var in inspect.Input
	r := &inspection{}

	h.step(stageSurface, fmt.Sprintf("Reading the surface of %s (read-only) …", d.ID))
	r.read, in.ReadSkip = a.inspectSurface(ctx, d, h.read)
	in.ReadTest = r.read

	if ctx.Err() == nil {
		r.data, in.SelfTest, r.readErr = a.inspectSMART(ctx, d, opt.selfTest, h)
	} else {
		in.SelfTest.Skipped = "the check was stopped"
	}
	s := r.data
	in.HasSMART = s.HasSMART()
	if in.HasSMART {
		in.Health = health.Evaluate(s)
		if signs := health.ResetSigns(s); len(signs) > 0 {
			in.Tampered = signs[0]
		}
		if s.PowerOnTime != nil {
			in.Hours = &s.PowerOnTime.Hours
		}
	}

	switch {
	case !opt.cloud:
		in.CloudSkip = "not looked up (-no-cloud)"
	case ctx.Err() != nil:
		in.CloudSkip = "the check was stopped"
	case !in.HasSMART || s.SerialNumber == "":
		in.CloudSkip = "no serial number to look up"
	default:
		h.step(stageHistory, "Looking up the drive's history in the SmartDisk Cloud …")
		hist, err := a.Cloud.DriveByModelSerial(ctx, s.ModelName, s.SerialNumber)
		switch {
		case cloud.IsNotFound(err):
		case err != nil:
			in.CloudSkip = "the SmartDisk Cloud could not be asked: " + err.Error()
		default:
			r.history = hist
			for _, e := range hist.Reports {
				in.Cloud = append(in.Cloud, inspect.Earlier{ID: e.ID, PowerOnHours: e.PowerOnHours, Flags: e.Flags})
			}
		}
	}

	r.interrupted = ctx.Err() != nil
	r.result = inspect.Evaluate(in)
	return r
}

// inspectSurface runs the default read test, or says why it could not.
func (a *App) inspectSurface(ctx context.Context, d *disk.Disk, progress func(readtest.Event)) (*readtest.Result, string) {
	f, err := a.Sys.OpenRaw(d)
	if err != nil {
		return nil, "the disk could not be opened: " + a.rawAccessErr(err).Error()
	}
	defer f.Close()
	cfg := readtest.Defaults
	cfg.Size, cfg.BlockSize, cfg.SolidState = d.Size, d.BlockSize, d.SolidState != nil && *d.SolidState
	res, err := readtest.Run(ctx, f, cfg, a.Now, progress)
	if err != nil {
		return nil, "the read test failed: " + err.Error()
	}
	return res, ""
}

// inspectSMART reads SMART and runs the short self-test: through macOS for
// internal disks, in one USB session for USB disks.
func (a *App) inspectSMART(ctx context.Context, d *disk.Disk, selfTest bool, h inspectHooks) (*smart.Data, inspect.SelfTest, error) {
	h.step(stageSMART, "Reading SMART …")
	var (
		s   *smart.Data
		err error
		st  inspect.SelfTest
	)
	test := func(ops selftest.Ops) {
		switch {
		case !s.HasSMART():
			st.Skipped = "SMART could not be read"
		case !selfTest:
			st.Skipped = "not run (-no-selftest)"
		default:
			var fresh *smart.Data
			if st, fresh = a.inspectSelfTest(ctx, d, ops, h); fresh.HasSMART() {
				s = fresh
			}
		}
	}

	switch {
	case d.USB == nil:
		s, err = a.Sys.ReadSMART(ctx, d)
		test(selftest.Ops{
			Read:  func() (*smart.Data, error) { return a.Sys.ReadSMART(ctx, d) },
			Start: func(sub byte) error { return a.Sys.StartSelfTest(d, sub) },
		})
	case a.usbNote(d) != "":
		s, err = a.Sys.ReadSMART(ctx, d)
		st.Skipped = a.usbNote(d)
	default:
		step := func(format string, v ...any) { h.step(stageSMART, fmt.Sprintf(format, v...)) }
		sessErr := a.usbSession(d, step, func(dev *sat.Device) error {
			s, err = a.readOverUSB(d, dev, step)
			if a.nvmeBridge(d) {
				st.Skipped = errNVMeSelfTest.Error()
				return nil
			}
			test(selftest.Ops{
				Read:  func() (*smart.Data, error) { return a.decodeUSB(dev.ReadSectors(a.drivedb(), func(string, ...any) {})) },
				Start: dev.StartSelfTest,
			})
			return nil
		})
		if sessErr != nil {
			err = sessErr
		}
	}
	if st == (inspect.SelfTest{}) && !s.HasSMART() { // the USB session failed before the test
		st.Skipped = "SMART could not be read"
	}
	return s, st, err
}

// inspectSelfTest runs the short self-test and waits for it. It returns the
// SMART data read at the end.
func (a *App) inspectSelfTest(ctx context.Context, d *disk.Disk, ops selftest.Ops, h inspectHooks) (inspect.SelfTest, *smart.Data) {
	plan, err := selftest.Prepare(ops, false)
	var running *selftest.RunningError
	switch {
	case errors.Is(err, selftest.ErrNVMe):
		return inspect.SelfTest{Skipped: a.nvmeSelfTestNote()}, nil
	case errors.As(err, &running):
		return inspect.SelfTest{Skipped: "another self-test is already running on the drive"}, nil
	case err != nil:
		return inspect.SelfTest{Skipped: "the self-test could not be prepared: " + err.Error()}, nil
	}
	h.step(stageSelfTest, fmt.Sprintf("Running the drive's short self-test (%s) …", selftest.MinutesString(plan.Minutes)))
	if err := ops.Start(plan.Sub); err != nil {
		return inspect.SelfTest{Skipped: "the self-test could not be started: " + err.Error()}, nil
	}
	w := selftest.Waiter{Ops: ops, Poll: SelfTestPoll, Now: a.Now, Progress: h.selfTest}
	if d.USB == nil {
		w.Ops.Start = func(byte) error { return errKeepsRunning }
	}
	s, err := w.Wait(ctx, plan.Minutes)
	switch {
	case ctx.Err() != nil:
		return inspect.SelfTest{Skipped: "the check was stopped"}, nil
	case errors.Is(err, selftest.ErrTimeout):
		return inspect.SelfTest{Skipped: "the self-test takes longer than expected – it keeps running on the drive"}, nil
	case err != nil:
		return inspect.SelfTest{Skipped: "reading the self-test's progress failed: " + err.Error()}, nil
	}
	entry, passed, err := selftest.Outcome(s)
	if err != nil {
		return inspect.SelfTest{Status: err.Error()}, s
	}
	return inspect.SelfTest{Passed: passed, Status: entry.Status.String}, s
}

// inspectExit is 3 for "avoid", 4 for "caution", 1 when the drive could not
// be judged, 130 when stopped.
func inspectExit(r *inspection) int {
	switch {
	case r.interrupted:
		return 130
	case r.result.Advice == inspect.Avoid:
		return 3
	case r.result.Advice == inspect.Caution:
		return 4
	case r.result.Advice == inspect.Unknown:
		return 1
	}
	return 0
}

// inspectFlags adds the flags of inspect.
func inspectFlags(fs *flag.FlagSet) (noSelfTest, noCloud *bool) {
	return fs.Bool("no-selftest", false, "skip the drive's short self-test"),
		fs.Bool("no-cloud", false, "do not look up the drive's history in the SmartDisk Cloud")
}

func (a *App) cmdInspect(ctx context.Context, args []string) int {
	fs := a.newFlags("inspect", inspectUsage)
	noSelfTest, noCloud := inspectFlags(fs)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 1 || (len(pos) == 0 && !a.Interactive) {
		fs.Usage()
		return 2
	}
	if a.needRoot("The used-drive check needs root privileges for raw device access", "inspect "+strings.Join(args, " ")) {
		return 1
	}
	d, err := a.pickOne(ctx, pos)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		return a.fail(err)
	}
	p := a.out()
	p.Header(fmt.Sprintf("Used-drive check %s · %s · %s", d.ID, d.Model, term.Bytes(float64(d.Size))))
	a.println("  SmartDisk reads samples of the surface, reads SMART, runs the drive's short self-test and")
	a.println("  looks up its history in the SmartDisk Cloud – to tell whether a used drive is worth buying.")
	a.println(a.paint(term.Dim, "  Read-only – nothing is written to the disk. Press Ctrl-C to stop."))
	a.println()
	if d.USB != nil && a.usbNote(d) == "" {
		// SMART over USB takes the disk away from the system for a moment.
		a.println(a.paint(term.Dim, "  To read SMART over USB, "+d.ID+" is ejected for a moment and mounted again afterwards."))
		if a.Interactive && !a.ask(a.paint(term.Bold, "Eject it and continue? [Y/n] "), true) {
			a.println()
			return 0
		}
		a.println()
	}

	pr := &progress{a: a}
	r := a.runInspect(ctx, d, inspectOptions{selfTest: !*noSelfTest, cloud: !*noCloud}, inspectHooks{
		step: func(_, s string) { pr.clear(); a.logf("%s", s) },
		read: func(e readtest.Event) {
			switch e.Phase {
			case readtest.PhaseSequential:
				pr.show(false, "  %s: %3.0f %%  %s", e.Label, float64(e.Done)*100/float64(max(e.Total, 1)), term.MBps(e.Rate))
			case readtest.PhaseSamples:
				pr.show(true, "  Samples: %d/%d  errors: %d", e.Sample, e.Samples, e.Errors)
			}
		},
		selfTest: func(done int, el time.Duration) {
			pr.show(true, "  Self-test: %3d %% done · %s elapsed", done, term.Duration(el))
		},
	})
	pr.clear()
	a.println()
	if r.interrupted {
		a.println(a.paint(term.Yellow, "  Stopped – the advice only covers what was checked so far."))
	}
	for _, c := range r.result.Checks {
		p.Row(c.Name, a.paint(checkCode(c.Status), "● ")+c.Text)
	}
	if r.history != nil && r.history.Count > 0 {
		p.Row("Drive history", r.history.URL)
	}
	p.Row("Advice", a.paint(term.Bold+adviceCode(r.result.Advice), "● "+r.result.Advice.Text()))
	a.println(a.paint(term.Dim, "  Documented by SmartDisk: what the drive reported and returned while it was checked."))
	a.println()

	if s := r.data; s.HasSMART() && !r.interrupted {
		var rt *cloud.ReadTest
		if r.read != nil {
			rt = r.read.Summary()
		}
		if a.askUpload("this check with its read test", driveid.ID(s.ModelName, s.SerialNumber)) {
			a.uploadAndPrint(ctx, d, s, rt)
		}
	}
	return inspectExit(r)
}

func checkCode(s inspect.Status) string {
	switch s {
	case inspect.OK:
		return term.Green
	case inspect.Warn:
		return term.Yellow
	case inspect.Bad:
		return term.Red
	}
	return term.Dim
}

func adviceCode(a inspect.Advice) string {
	switch a {
	case inspect.Recommended:
		return report.LevelCode(health.Good)
	case inspect.Caution:
		return report.LevelCode(health.Caution)
	case inspect.Avoid:
		return report.LevelCode(health.Bad)
	}
	return term.Dim
}

// newInspection builds the JSON result.
func (a *App) newInspection(d *disk.Disk, r *inspection) *api.Inspection {
	out := &api.Inspection{
		Advice: string(r.result.Advice), Text: r.result.Advice.Text(),
		Checks: []api.InspectionCheck{}, Interrupted: r.interrupted,
	}
	for _, c := range r.result.Checks {
		out.Checks = append(out.Checks, api.InspectionCheck{Name: c.Name, Status: string(c.Status), Text: c.Text})
	}
	var rt *cloud.ReadTest
	if r.read != nil {
		out.ReadTest = api.NewReadTest(r.read)
		rt = r.read.Summary()
	}
	rep := api.NewReport(d, r.data, r.readErr, a.usbNote(d))
	if body, err := a.payload(d, r.data, rt); err == nil && !r.interrupted {
		rep.Capture = string(body)
	}
	out.Report = &rep
	if h := r.history; h != nil {
		out.CloudDriveURL, out.CloudReports = h.URL, h.Count
	}
	return out
}

func (a *App) jsonInspect(ctx context.Context, args []string) int {
	s := api.NewStream(a.Stdout)
	fs := a.jsonFlags("inspect")
	noSelfTest, noCloud := inspectFlags(fs)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return a.streamFail(s, errors.New("usage: smartdisk inspect --json <disk> [-no-selftest] [-no-cloud]"), 2)
	}
	d, code := a.streamDisk(s, pos, "inspect")
	if d == nil {
		return code
	}
	if !a.root() {
		return a.streamFail(s, errors.New("the used-drive check needs administrator rights for raw device access"), 1)
	}
	var last time.Time
	r := a.runInspect(ctx, d, inspectOptions{selfTest: !*noSelfTest, cloud: !*noCloud}, inspectHooks{
		step: func(stage, msg string) { s.Emit(api.Event{Type: "step", Phase: stage, Message: msg}) },
		read: func(e readtest.Event) {
			ev := api.Event{Type: "progress", Label: e.Label, Done: e.Done, Total: e.Total, BytesPerSecond: e.Rate,
				Sample: e.Sample, Samples: e.Samples, ReadErrors: e.Errors, SlowReads: e.Slow}
			force := false
			switch e.Phase {
			case readtest.PhaseSequential:
				ev.Phase, force = "sequential", e.Done == e.Total
				if e.Total > 0 {
					ev.Percent = float64(e.Done) * 100 / float64(e.Total)
				}
			default:
				ev.Phase, ev.Percent, force = "samples", e.Position, true
			}
			if now := a.Now(); force || now.Sub(last) >= ProgressInterval {
				last = now
				s.Emit(ev)
			}
		},
		selfTest: func(done int, _ time.Duration) {
			s.Emit(api.Event{Type: "progress", Phase: "selftest", Percent: float64(done)})
		},
	})
	s.Emit(api.Event{Type: "result", Inspection: a.newInspection(d, r)})
	return inspectExit(r)
}
