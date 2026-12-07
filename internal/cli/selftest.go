// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/selftest"
	"github.com/hostatlas-app/smartdisk/internal/smart"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

// SelfTestPoll is how often a running self-test is polled.
var SelfTestPoll = 10 * time.Second

type selftestFlags struct {
	extended, status, abort, wait bool
}

func (a *App) cmdSelftest(ctx context.Context, args []string) int {
	fs := a.newFlags("selftest", "Usage: smartdisk selftest [<disk>] [-extended [-wait]] [-status] [-abort]\n"+
		"       (USB disks need sudo)")
	var fl selftestFlags
	fs.BoolVar(&fl.extended, "extended", false, "run the extended self-test (whole surface, many hours on large disks)")
	fs.BoolVar(&fl.status, "status", false, "only show the state of the current / last self-test")
	fs.BoolVar(&fl.abort, "abort", false, "abort a running self-test (USB disks only)")
	fs.BoolVar(&fl.wait, "wait", false, "wait for the extended test to finish (the short test is always awaited)")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 1 || (len(pos) == 0 && !a.Interactive) {
		fs.Usage()
		return 2
	}
	disks, err := a.selectDisks(ctx, pos, false)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		return a.fail(err)
	}
	d := disks[0]

	var final *smart.Data // set when a test finished; reported after the session
	run := func(ops selftest.Ops) int {
		switch {
		case fl.status:
			return a.showSelfTestState(d, ops)
		case fl.abort:
			if err := ops.Start(ata.SelfTestAbort); err != nil {
				return a.fail(err)
			}
			a.println("Self-test aborted.")
			return 0
		}
		var code int
		code, final = a.runSelfTest(ctx, d, ops, fl.extended, fl.wait || !fl.extended)
		return code
	}
	finish := func(code int) int {
		if final != nil {
			a.printReport(d, final, nil)
			a.offerUpload(ctx, d, final)
		}
		return code
	}

	if d.USB == nil {
		if fl.abort && !a.abortsInternal() {
			a.errorln("macOS offers no way to abort a self-test on internal drives.")
			return 1
		}
		return finish(run(selftest.Ops{
			Read:  func() (*smart.Data, error) { return a.Sys.ReadSMART(ctx, d) },
			Start: func(sub byte) error { return a.Sys.StartSelfTest(d, sub) },
		}))
	}

	if a.nvmeBridge(d) {
		a.errorln(errNVMeSelfTest.Error() + ".")
		return 1
	}
	if !a.root() {
		a.errorf("Self-tests on USB disks need root privileges:\n  sudo %s selftest %s\n", a.Prog, d.ID)
		return 1
	}
	code := 1
	err = a.usbSession(d, a.logf, func(dev *sat.Device) error {
		code = run(selftest.Ops{
			Read:  func() (*smart.Data, error) { return a.decodeUSB(dev.ReadSectors(a.drivedb(), func(string, ...any) {})) },
			Start: dev.StartSelfTest,
		})
		return nil
	})
	if err != nil {
		return a.fail(err)
	}
	// The disk is back with macOS here, so the report and the upload
	// question do not keep it ejected.
	return finish(code)
}

// errNVMeSelfTest: Realtek's pass-through carries no Device Self-test command.
var errNVMeSelfTest = errors.New("self-tests cannot be started through a USB-to-NVMe adapter")

func (a *App) showSelfTestState(d *disk.Disk, ops selftest.Ops) int {
	s, err := ops.Read()
	if !s.HasSMART() {
		a.errorln(noSMARTMessage(err))
		return 1
	}
	p := a.out()
	p.Header(d.ID + " · " + s.ModelName + " · self-test")
	if rem, ok := s.SelfTestRunning(); ok {
		p.Row("State", a.paint(term.Cyan, fmt.Sprintf("running – %d %% remaining", rem)))
	} else {
		p.Row("State", "no self-test running")
	}
	a.printSelfTestLog(s)
	return 0
}

func (a *App) printSelfTestLog(s *smart.Data) {
	p := a.out()
	tests := s.SelfTests()
	if len(tests) == 0 {
		p.Row("Last self-test", a.paint(term.Dim, "none recorded"))
		return
	}
	for i, t := range tests {
		if i == 5 {
			break
		}
		c := term.Green
		switch {
		case t.Status.Passed == nil:
			c = term.Dim
		case !*t.Status.Passed:
			c = term.Red
		}
		label := ""
		if i == 0 {
			label = "Self-test log"
		}
		p.Row(label, fmt.Sprintf("%-18s %s  at %s h", t.Type.String, a.paint(c, t.Status.String), term.Thousands(t.LifetimeHours)))
	}
}

// runSelfTest starts a test; when it waits for the result it returns the
// final SMART data so the caller can print the report.
func (a *App) runSelfTest(ctx context.Context, d *disk.Disk, ops selftest.Ops, extended, wait bool) (int, *smart.Data) {
	plan, err := selftest.Prepare(ops, extended)
	var running *selftest.RunningError
	switch {
	case errors.Is(err, selftest.ErrNVMe):
		a.errorln(a.nvmeSelfTestNote() + " – smartdisk can only run them on SATA drives\n(internal or over USB).")
		return 1, nil
	case errors.As(err, &running):
		a.printf("A self-test is already running (%d %% remaining). Use -status to check it", running.Remaining)
		if d.USB != nil {
			a.printf(" or -abort to stop it")
		}
		a.println(".")
		return 1, nil
	case errors.Is(err, selftest.ErrNoSMART):
		a.errorln(noSMARTMessage(err))
		return 1, nil
	case err != nil:
		a.errorln("Error:", err)
		return 1, nil
	}
	p := a.out()
	p.Header(fmt.Sprintf("%s · %s · %s self-test", d.ID, plan.Model, plan.Kind()))
	p.Row("Expected duration", selftest.MinutesString(plan.Minutes)+" (drive's own estimate)")
	if err := ops.Start(plan.Sub); err != nil {
		a.errorln("Error starting the self-test:", err)
		return 1, nil
	}
	p.Row("Started", a.Now().Format("15:04:05"))

	if !wait {
		cmd := "smartdisk selftest -status " + d.ID
		if d.USB != nil {
			cmd = "sudo " + cmd
		}
		a.println()
		a.println("The drive now tests itself in the background. Keep it connected and powered;")
		a.println("normal use is possible but slows the test down. Check the progress with:")
		a.println("  " + cmd)
		a.println()
		return 0, nil
	}

	pr := &progress{a: a}
	w := selftest.Waiter{Ops: ops, Poll: SelfTestPoll, Now: a.Now, Progress: func(done int, el time.Duration) {
		pr.show(true, "  Self-test running: %3d %% done · %s elapsed", done, term.Duration(el))
	}}
	if d.USB == nil && !a.abortsInternal() {
		// macOS cannot abort a test on internal drives: on Ctrl-C just stop
		// waiting; the drive finishes the test on its own.
		w.Ops.Start = func(byte) error { return errKeepsRunning }
	}
	s, err := w.Wait(ctx, plan.Minutes)
	pr.clear()
	switch {
	case errors.Is(err, selftest.ErrAborted):
		a.println("Stopped – the self-test was aborted.")
		return 130, nil
	case errors.Is(err, errKeepsRunning):
		a.println("Stopped – the drive finishes the self-test on its own; check it with -status.")
		return 130, nil
	case errors.Is(err, selftest.ErrTimeout):
		a.println("The self-test takes longer than expected; it keeps running in the background.")
		return 1, nil
	case err != nil:
		a.errorln("Error reading the progress:", err)
		return 1, nil
	}

	a.println()
	entry, passed, err := selftest.Outcome(s)
	if err == nil {
		c := term.Green
		if passed == nil || !*passed {
			c = term.Red
		}
		p.Row("Result", a.paint(term.Bold+c, "● "+entry.Status.String))
	}
	a.println()
	if passed != nil && !*passed {
		return 3, s
	}
	return 0, s
}

var errKeepsRunning = errors.New("the self-test keeps running")

// noSMARTMessage renders "Error: no SMART data: <why>".
func noSMARTMessage(err error) string {
	msg := "Error: no SMART data"
	if err != nil {
		if why := strings.TrimSpace(strings.TrimPrefix(err.Error(), selftest.ErrNoSMART.Error())); why != "" {
			msg += ": " + why
		}
	}
	return msg
}
