// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package selftest runs the drive's own self-tests (ATA SMART EXECUTE
// OFF-LINE IMMEDIATE). The drive tests itself; the short test takes a few
// minutes, the extended test reads the whole surface and can take many hours.
// Starting a test does not change any data.
//
// How the drive is reached (IOKit or USB pass-through) is injected, as are
// the clock and the waiting, so the whole flow is tested without hardware.
package selftest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// Ops is how the runner talks to one drive.
type Ops struct {
	// Read returns the current SMART state (it may return data and an error).
	Read func() (*smart.Data, error)
	// Start sends ata.SelfTestShort, SelfTestExtended or SelfTestAbort.
	Start func(sub byte) error
}

var (
	ErrNoSMART  = errors.New("no SMART data")
	ErrNVMe     = errors.New("macOS does not let programs start self-tests on NVMe SSDs – smartdisk can only run them on SATA drives (internal or over USB)")
	ErrTimeout  = errors.New("the self-test takes longer than expected; it keeps running in the background")
	ErrAborted  = errors.New("stopped – the self-test was aborted")
	ErrNoResult = errors.New("the self-test finished but the drive's log has no entry for it")
)

// RunningError reports a self-test that is already in progress.
type RunningError struct{ Remaining int }

func (e *RunningError) Error() string {
	return fmt.Sprintf("a self-test is already running (%d %% remaining)", e.Remaining)
}

// Plan is a self-test about to be started.
type Plan struct {
	Extended bool
	Sub      byte
	Minutes  int // the drive's own estimate (at least 1)
	Model    string
}

// Kind is "short" or "extended".
func (p Plan) Kind() string {
	if p.Extended {
		return "extended"
	}
	return "short"
}

// Prepare reads the drive and checks that a test can be started.
func Prepare(ops Ops, extended bool) (*Plan, error) {
	d, err := ops.Read()
	if !d.HasSMART() {
		return nil, errors.Join(ErrNoSMART, err)
	}
	if d.NvmeLog != nil {
		return nil, ErrNVMe
	}
	if rem, ok := d.SelfTestRunning(); ok {
		return nil, &RunningError{rem}
	}
	p := &Plan{Extended: extended, Sub: ata.SelfTestShort, Minutes: 2, Model: d.ModelName}
	if extended {
		p.Sub = ata.SelfTestExtended
	}
	if st := d.AtaSmartData; st != nil {
		p.Minutes = max(st.SelfTest.PollingMinutes.Short, 1)
		if extended {
			p.Minutes = max(st.SelfTest.PollingMinutes.Extended, 1)
		}
	}
	return p, nil
}

// Waiter polls a running self-test.
type Waiter struct {
	Ops      Ops
	Poll     time.Duration                                    // default 10 s
	Now      func() time.Time                                 // default time.Now
	Sleep    func(ctx context.Context, d time.Duration) error // default: timer or ctx
	Progress func(done int, elapsed time.Duration)            // optional
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	// A canceled context wins even when the timer is also ready (select
	// would otherwise pick at random).
	if err := ctx.Err(); err != nil {
		return err
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Deadline is how long Wait waits for a test the drive estimates at minutes:
// three times the estimate plus ten minutes, since drives under load or with
// weak areas run well over their estimate.
func Deadline(minutes int) time.Duration {
	return time.Duration(minutes*3+10) * time.Minute
}

// Wait polls until the test is no longer running and returns the final SMART
// data. When ctx is canceled the test is aborted (ErrAborted, or the abort
// error). After Deadline(minutes) it gives up with ErrTimeout and leaves the
// test running.
func (w Waiter) Wait(ctx context.Context, minutes int) (*smart.Data, error) {
	poll, now, sleep := w.Poll, w.Now, w.Sleep
	if poll <= 0 {
		poll = 10 * time.Second
	}
	if now == nil {
		now = time.Now
	}
	if sleep == nil {
		sleep = sleepCtx
	}
	start := now()
	deadline := start.Add(Deadline(minutes))
	for {
		if err := sleep(ctx, poll); err != nil {
			if abortErr := w.Ops.Start(ata.SelfTestAbort); abortErr != nil {
				return nil, fmt.Errorf("stopped, but aborting the self-test failed: %w", abortErr)
			}
			return nil, ErrAborted
		}
		cur, err := w.Ops.Read()
		if !cur.HasSMART() {
			return nil, fmt.Errorf("reading the progress: %w", errors.Join(ErrNoSMART, err))
		}
		rem, running := cur.SelfTestRunning()
		if !running {
			return cur, nil
		}
		if w.Progress != nil {
			w.Progress(100-rem, now().Sub(start))
		}
		if now().After(deadline) {
			return nil, ErrTimeout
		}
	}
}

// Outcome is the newest self-test log entry: passed is nil when the log has
// no verdict (e.g. aborted by the host).
func Outcome(d *smart.Data) (entry smart.SelfTest, passed *bool, err error) {
	tests := d.SelfTests()
	if len(tests) == 0 {
		return smart.SelfTest{}, nil, ErrNoResult
	}
	return tests[0], tests[0].Status.Passed, nil
}

// MinutesString renders a duration estimate.
func MinutesString(m int) string {
	if m >= 120 {
		return fmt.Sprintf("about %d h %02d min", m/60, m%60)
	}
	return fmt.Sprintf("about %d min", max(m, 1))
}
