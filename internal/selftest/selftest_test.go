// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package selftest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// fakeDrive simulates a SATA drive running self-tests on a fake clock.
type fakeDrive struct {
	now       time.Time
	remaining int // -1 = idle; 0..90 = running (percent remaining)
	perPoll   int // percent done per poll
	result    string
	passed    *bool
	started   []byte
	nvme      bool
	short     int // polling minutes
	extended  int
	startErr  error
	readErr   error
	noSMART   bool
	log       []smart.SelfTest
}

func newDrive() *fakeDrive {
	return &fakeDrive{now: time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC), remaining: -1, perPoll: 30, short: 2, extended: 1200}
}

func ptr[T any](v T) *T { return &v }

func (f *fakeDrive) data() *smart.Data {
	d := &smart.Data{ModelName: "WDC WD120EDBZ-11B1HA0", SmartStatus: &smart.Status{Passed: true}}
	if f.noSMART {
		return &smart.Data{ModelName: "X"}
	}
	if f.nvme {
		d.NvmeLog = &smart.NvmeHealth{}
		return d
	}
	st := &smart.SelfTestState{}
	st.SelfTest.PollingMinutes.Short = f.short
	st.SelfTest.PollingMinutes.Extended = f.extended
	if f.remaining >= 0 {
		st.SelfTest.Status.Value = 0xF0 | f.remaining/10
		st.SelfTest.Status.RemainingPercent = ptr(f.remaining / 10 * 10)
	}
	d.AtaSmartData = st
	d.AtaSmartSelfTestLog.Standard.Table = f.log
	return d
}

func (f *fakeDrive) ops() Ops {
	return Ops{
		Read: func() (*smart.Data, error) { return f.data(), f.readErr },
		Start: func(sub byte) error {
			f.started = append(f.started, sub)
			if f.startErr != nil {
				return f.startErr
			}
			switch sub {
			case ata.SelfTestAbort:
				f.remaining = -1
				f.log = append([]smart.SelfTest{{Status: smart.SelfTestStatus{String: "Aborted by host"}}}, f.log...)
			default:
				f.remaining = 90
			}
			return nil
		},
	}
}

// waiter advances the fake clock on every sleep and lets the test progress.
func (f *fakeDrive) waiter(poll time.Duration) Waiter {
	return Waiter{
		Ops: f.ops(), Poll: poll, Now: func() time.Time { return f.now },
		Sleep: func(ctx context.Context, d time.Duration) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			f.now = f.now.Add(d)
			if f.remaining >= 0 {
				f.remaining -= f.perPoll
				if f.remaining < 0 {
					f.remaining = -1
					f.log = append([]smart.SelfTest{{Type: smart.Text{String: "Short offline"},
						Status: smart.SelfTestStatus{String: f.result, Passed: f.passed}, LifetimeHours: 4506}}, f.log...)
				}
			}
			return nil
		},
	}
}

func TestPrepare(t *testing.T) {
	f := newDrive()
	p, err := Prepare(f.ops(), false)
	if err != nil {
		t.Fatal(err)
	}
	if p.Sub != ata.SelfTestShort || p.Minutes != 2 || p.Kind() != "short" || p.Model != "WDC WD120EDBZ-11B1HA0" {
		t.Errorf("short plan %+v", p)
	}
	p, _ = Prepare(f.ops(), true)
	if p.Sub != ata.SelfTestExtended || p.Minutes != 1200 || p.Kind() != "extended" {
		t.Errorf("extended plan %+v", p)
	}
	f.short = 0
	if p, _ = Prepare(f.ops(), false); p.Minutes != 1 {
		t.Errorf("zero estimate gives %d", p.Minutes)
	}
	if len(f.started) != 0 {
		t.Error("Prepare must not start anything")
	}
}

func TestPrepareRefuses(t *testing.T) {
	f := newDrive()
	f.noSMART = true
	f.readErr = errors.New("IOKit says no")
	if _, err := Prepare(f.ops(), false); !errors.Is(err, ErrNoSMART) || !errors.Is(err, f.readErr) {
		t.Errorf("no SMART: %v", err)
	}
	f = newDrive()
	f.nvme = true
	if _, err := Prepare(f.ops(), false); !errors.Is(err, ErrNVMe) {
		t.Errorf("nvme: %v", err)
	}
	f = newDrive()
	f.remaining = 40
	var re *RunningError
	if _, err := Prepare(f.ops(), false); !errors.As(err, &re) || re.Remaining != 40 || !strings.Contains(err.Error(), "40 %") {
		t.Errorf("running: %v", err)
	}
}

func TestPrepareWithoutStateSector(t *testing.T) {
	ops := Ops{Read: func() (*smart.Data, error) {
		return &smart.Data{SmartStatus: &smart.Status{Passed: true}}, nil
	}}
	p, err := Prepare(ops, true)
	if err != nil || p.Minutes != 2 {
		t.Errorf("plan %+v, %v", p, err)
	}
}

func TestWaitPassed(t *testing.T) {
	f := newDrive()
	f.result, f.passed = "Completed without error", ptr(true)
	ops := f.ops()
	if err := ops.Start(ata.SelfTestShort); err != nil {
		t.Fatal(err)
	}
	var progress []int
	w := f.waiter(10 * time.Second)
	w.Progress = func(done int, _ time.Duration) { progress = append(progress, done) }
	d, err := w.Wait(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	entry, passed, err := Outcome(d)
	if err != nil || passed == nil || !*passed || entry.Status.String != "Completed without error" {
		t.Errorf("outcome %+v %v %v", entry, passed, err)
	}
	if len(progress) != 3 || progress[0] != 40 || progress[2] != 100 {
		t.Errorf("progress %v", progress)
	}
}

func TestWaitFailed(t *testing.T) {
	f := newDrive()
	f.result, f.passed = "Completed: read failure", ptr(false)
	_ = f.ops().Start(ata.SelfTestShort)
	d, err := f.waiter(time.Second).Wait(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, passed, _ := Outcome(d); passed == nil || *passed {
		t.Errorf("passed %v", passed)
	}
}

func TestWaitInterruptAborts(t *testing.T) {
	f := newDrive()
	_ = f.ops().Start(ata.SelfTestExtended)
	ctx, cancel := context.WithCancel(context.Background())
	w := f.waiter(time.Second)
	w.Progress = func(int, time.Duration) { cancel() }
	if _, err := w.Wait(ctx, 1200); !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v", err)
	}
	if got := f.started; len(got) != 2 || got[1] != ata.SelfTestAbort {
		t.Errorf("commands %v", got)
	}

	// A failing abort is reported.
	f = newDrive()
	_ = f.ops().Start(ata.SelfTestExtended)
	f.startErr = errors.New("adapter gone")
	ctx, cancel = context.WithCancel(context.Background())
	cancel()
	if _, err := f.waiter(time.Second).Wait(ctx, 1200); !errors.Is(err, f.startErr) {
		t.Errorf("err = %v", err)
	}
}

func TestWaitTimeout(t *testing.T) {
	f := newDrive()
	f.perPoll = 0 // stuck at 90 %
	_ = f.ops().Start(ata.SelfTestShort)
	polls := 0
	w := f.waiter(time.Minute)
	w.Progress = func(int, time.Duration) { polls++ }
	if _, err := w.Wait(context.Background(), 2); !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v", err)
	}
	// Deadline 2*3+10 = 16 min with 1-minute polls: gives up after the 17th poll.
	if polls != 17 {
		t.Errorf("%d polls", polls)
	}
	if len(f.started) != 1 {
		t.Error("timeout must leave the test running")
	}
}

func TestWaitReadFailure(t *testing.T) {
	f := newDrive()
	_ = f.ops().Start(ata.SelfTestShort)
	f.noSMART = true
	f.readErr = errors.New("gone")
	if _, err := f.waiter(time.Second).Wait(context.Background(), 2); !errors.Is(err, ErrNoSMART) || !errors.Is(err, f.readErr) {
		t.Errorf("err = %v", err)
	}
}

func TestWaitDefaults(t *testing.T) {
	// Real sleep with a canceled context returns at once and aborts.
	f := newDrive()
	_ = f.ops().Start(ata.SelfTestShort)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if _, err := (Waiter{Ops: f.ops()}).Wait(ctx, 2); !errors.Is(err, ErrAborted) {
		t.Errorf("err = %v", err)
	}
	if time.Since(start) > time.Second {
		t.Error("canceled wait did not return at once")
	}
	if err := sleepCtx(context.Background(), time.Millisecond); err != nil {
		t.Error(err)
	}
	// A canceled context always wins over an expired timer.
	for i := 0; i < 1000; i++ {
		if err := sleepCtx(ctx, 0); err == nil {
			t.Fatal("canceled context ignored")
		}
	}
}

func TestOutcomeEmpty(t *testing.T) {
	if _, _, err := Outcome(&smart.Data{}); !errors.Is(err, ErrNoResult) {
		t.Errorf("err = %v", err)
	}
	if _, _, err := Outcome(nil); !errors.Is(err, ErrNoResult) {
		t.Errorf("nil: %v", err)
	}
}

func TestMinutesString(t *testing.T) {
	cases := map[int]string{0: "about 1 min", 2: "about 2 min", 119: "about 119 min", 120: "about 2 h 00 min", 1265: "about 21 h 05 min"}
	for m, want := range cases {
		if got := MinutesString(m); got != want {
			t.Errorf("MinutesString(%d) = %q, want %q", m, got, want)
		}
	}
	if Deadline(2) != 16*time.Minute {
		t.Errorf("deadline %v", Deadline(2))
	}
}
