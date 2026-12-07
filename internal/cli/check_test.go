// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// withPending is the WD's data with n sectors waiting for reallocation.
func withPending(t *testing.T, n int64) *smart.Data {
	d := elementsData(t)
	d.Attr(197).Raw.Value = n
	return d
}

func TestCheckPrintsOneLinePerDisk(t *testing.T) {
	h := newHarness(t)
	code := h.run("check")
	h.expect(t, code, 0, []string{"disk0    APPLE SSD AP0512Z", "GOOD", "disk1", "disk12", "UNKNOWN  no SMART-capable driver"}, nil)
	if n := strings.Count(h.out(), "\n"); n != 4 {
		t.Errorf("%d lines:\n%s", n, h.out())
	}
}

func TestCheckExitsWithTheWorstRating(t *testing.T) {
	h := newHarness(t)
	h.sys.data["disk1"] = withPending(t, 8)
	code := h.run("check", "-q")
	h.expect(t, code, 4, []string{"disk1", "CAUTION", "\n         "}, nil)
	if strings.Contains(h.out(), "disk0") || strings.Contains(h.out(), "disk12") {
		t.Errorf("-q printed a GOOD or unreadable disk:\n%s", h.out())
	}
}

func TestCheckChosenDisksAndErrors(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("check", "disk0"), 0, []string{"disk0"}, nil)
	if strings.Contains(h.out(), "disk1") {
		t.Errorf("read more than disk0:\n%s", h.out())
	}
	h = newHarness(t)
	h.expect(t, h.run("check", "disk9"), 1, nil, []string{"disk disk9 not found"})
	h = newHarness(t)
	h.sys.disks = nil
	h.expect(t, h.run("check"), 1, nil, []string{"diskutil failed"})
	h = newHarness(t)
	h.expect(t, h.run("check", "-nope"), 2, nil, []string{"Usage: smartdisk check"})
	h = newHarness(t)
	h.expect(t, h.run("check", "-usb"), 1, nil, []string{"sudo smartdisk check -usb"})
}

func TestCheckOverUSB(t *testing.T) {
	h := newHarness(t).root()
	code := h.run("check", "-usb", "disk12")
	h.expect(t, code, 0, []string{"disk12", "WDC WD120EDBZ"}, nil)
	if h.sys.sessions != 1 {
		t.Errorf("%d USB sessions", h.sys.sessions)
	}
}

// watchRounds runs watch with between(round) called before each further
// round; it ends after the last.
func watchRounds(h *harness, rounds int, between func(round int), args ...string) int {
	round := 0
	h.app.Wait = func(ctx context.Context, d time.Duration) error {
		round++
		if round == rounds {
			return context.Canceled
		}
		between(round)
		return nil
	}
	return h.run(append([]string{"watch"}, args...)...)
}

func TestWatchReportsWhatGotWorse(t *testing.T) {
	h := newHarness(t)
	code := watchRounds(h, 4, func(round int) {
		switch round {
		case 1:
			h.sys.data["disk1"] = withPending(t, 8)
		case 2:
			h.sys.data["disk1"] = withPending(t, 0) // better is not news
		}
	}, "-exec", "say disk")
	h.expect(t, code, 130, []string{
		"2026-11-11 12:00  disk0", "Watching – next check in 30:00 min",
		"disk1 WDC WD120EDBZ-11B1HA0 got worse: health GOOD → CAUTION, sectors waiting for reallocation 0 → 8",
	}, nil)
	if n := strings.Count(h.out(), "got worse"); n != 1 {
		t.Errorf("%d alerts:\n%s", n, h.out())
	}
	want := "/bin/sh -c say disk smartdisk disk1 WDC WD120EDBZ-11B1HA0 health GOOD → CAUTION, sectors waiting for reallocation 0 → 8"
	if len(h.runs) != 1 || h.runs[0] != want {
		t.Errorf("runs %q", h.runs)
	}
}

func TestWatchNoticesDisksThatCannotBeRead(t *testing.T) {
	h := newHarness(t)
	code := watchRounds(h, 4, func(round int) {
		switch round {
		case 1:
			h.sys.readErr["disk0"] = errors.New("disk is gone")
		case 2:
			delete(h.sys.readErr, "disk0")
		}
	}, "disk0", "-every", "1h")
	h.expect(t, code, 130, []string{
		"disk0 APPLE SSD AP0512Z can no longer be read: disk is gone",
		"disk0 APPLE SSD AP0512Z can be read again",
	}, nil)
	if strings.Contains(h.out(), "disk12") {
		t.Errorf("watched more than disk0:\n%s", h.out())
	}
}

func TestWatchExecFailuresAreReported(t *testing.T) {
	h := newHarness(t)
	h.runErr = errors.New("exit status 7")
	code := watchRounds(h, 3, func(round int) {
		if round == 1 {
			h.sys.data["disk1"] = withPending(t, 1)
		}
	}, "-exec", "false")
	h.expect(t, code, 130, nil, []string{"-exec failed: exit status 7"})
}

func TestWatchArguments(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("watch", "-every", "10s"), 2, nil, []string{"-every must be at least 1m"})
	h = newHarness(t)
	h.expect(t, h.run("watch", "-nope"), 2, nil, []string{"Usage: smartdisk watch"})
	h = newHarness(t)
	h.expect(t, h.run("watch", "-usb"), 1, nil, []string{"sudo smartdisk watch -usb"})
	h = newHarness(t)
	h.expect(t, h.runCancelled("watch"), 130, nil, nil)
	// A disk list that fails is reported, and watching goes on.
	h = newHarness(t)
	h.sys.disks = nil
	h.expect(t, watchRounds(h, 2, func(int) {}), 130, nil, []string{"diskutil failed"})
}

func TestWatchWaitsWithARealTimer(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	h.app.Now = func() time.Time { cancel(); return time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC) }
	if code := h.app.Main(ctx, []string{"watch", "disk0"}); code != 130 {
		t.Errorf("exit %d", code)
	}
}

func TestWatchWithoutExecOnlyPrints(t *testing.T) {
	h := newHarness(t)
	code := watchRounds(h, 3, func(round int) {
		if round == 1 {
			h.sys.data["disk1"] = withPending(t, 2)
		}
	}, "disk1")
	h.expect(t, code, 130, []string{"got worse: health GOOD → CAUTION"}, nil)
	if len(h.runs) != 0 {
		t.Errorf("ran %q", h.runs)
	}
}
