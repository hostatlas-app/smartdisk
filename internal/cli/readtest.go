// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/readtest"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

// progress rewrites one status line on stderr (only on a terminal).
type progress struct {
	a    *App
	last time.Time
}

func (p *progress) show(force bool, format string, v ...any) {
	if !p.a.StderrTTY {
		return
	}
	now := p.a.Now()
	if !force && now.Sub(p.last) < 250*time.Millisecond {
		return
	}
	p.last = now
	fmt.Fprintf(p.a.Stderr, "\r\033[K"+format, v...)
}

func (p *progress) clear() {
	if p.a.StderrTTY {
		fmt.Fprint(p.a.Stderr, "\r\033[K")
	}
}

func (a *App) cmdTest(ctx context.Context, args []string) int {
	fs := a.newFlags("test", "Usage: sudo smartdisk test [<disk>] [-full] [-samples N] [-chunk MiB] [-seq GiB] [-slow ms]")
	def := readtest.Defaults
	samples := fs.Int("samples", def.Samples, "number of samples spread across the whole disk")
	chunk := fs.Int("chunk", def.ChunkMiB, "MiB per sample")
	seq := fs.Int("seq", def.SeqGiB, "GiB read sequentially at the start and at the end")
	full := fs.Bool("full", false, "read the entire disk (takes many hours on large HDDs)")
	slowMs := fs.Int("slow", int(def.Slow.Milliseconds()), "reads slower than this many ms count as slow")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 1 || (len(pos) == 0 && !a.Interactive) {
		fs.Usage()
		return 2
	}
	if a.needRoot("The read test needs root privileges for raw device access", "test "+strings.Join(pos, " ")) {
		return 1
	}
	d, err := a.pickOne(ctx, pos)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		return a.fail(err)
	}
	cfg := readtest.Config{
		Size: d.Size, BlockSize: d.BlockSize, Full: *full, Samples: *samples, ChunkMiB: *chunk, SeqGiB: *seq,
		Slow: time.Duration(*slowMs) * time.Millisecond, SolidState: d.SolidState != nil && *d.SolidState,
	}
	if *slowMs < 1 || *samples < 2 || *chunk < 1 || *seq < 0 || cfg.Validate() != nil {
		a.errorln("Error: invalid parameters")
		return 2
	}

	f, err := a.Sys.OpenRaw(d)
	if err != nil {
		a.errorln("Error opening the device:", err)
		if !a.linux() && (errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM)) {
			a.errorln("macOS protects raw access to this disk even for root. Give your terminal app\n" +
				"Full Disk Access (System Settings → Privacy & Security → Full Disk Access) and try again.")
		}
		return 1
	}
	defer f.Close()

	p := a.out()
	p.Header(fmt.Sprintf("Read test %s · %s · %s", d.ID, d.Model, term.Bytes(float64(d.Size))))
	a.println(a.paint(term.Dim, "  Read-only – nothing is written to the disk. Press Ctrl-C to stop."))
	a.println()

	pr := &progress{a: a}
	res, err := readtest.Run(ctx, f, cfg, a.Now, func(e readtest.Event) {
		switch e.Phase {
		case readtest.PhaseSequential:
			if e.Done == e.Total { // section finished: its result line, right away
				pr.clear()
				a.printf("  %s %s\n", term.Pad(e.Label, 26), term.MBps(e.Rate))
				return
			}
			pr.show(false, "  %s: %3.0f %%  %s", e.Label, float64(e.Done)*100/float64(e.Total), term.MBps(e.Rate))
		case readtest.PhaseSamples:
			pr.show(true, "  Samples: %d/%d  (position %3.0f %%)  errors: %d", e.Sample, e.Samples, e.Position, e.Errors)
		case readtest.PhaseFull:
			pr.show(false, "  Full scan: %5.1f %%  %s  remaining ≈ %s  errors: %d  slow: %d",
				float64(e.Done)*100/float64(e.Total), term.MBps(e.Rate), elapsed(e.ETA), e.Errors, e.Slow)
		}
	})
	pr.clear()
	if err != nil {
		return a.fail(err)
	}
	a.printReadTest(p, res)

	if rt := res.Summary(); rt != nil {
		_ = f.Close() // the upload may read SMART over USB, which ejects the disk
		a.offerTestUpload(ctx, d, rt)
	}
	switch {
	case res.Level == health.Bad:
		return 3
	case res.Interrupted:
		return 130
	}
	return 0
}

func (a *App) printReadTest(p report.Printer, res *readtest.Result) {
	cfg := res.Config
	mean, lo, hi := res.SampleStats()
	switch {
	case len(res.Rates) == 0:
	case cfg.Full && !res.Interrupted: // a partial full scan has no meaningful average
		a.printf("  %s avg %s  (min %s, max %s)\n", term.Pad("Full scan", 26), term.MBps(res.AvgRate()), term.MBps(lo), term.MBps(hi))
	case !cfg.Full:
		a.printf("  %s avg %s  (min %s, max %s)\n", term.Pad(fmt.Sprintf("%d samples × %d MiB", len(res.Rates), cfg.ChunkMiB), 26),
			term.MBps(mean), term.MBps(lo), term.MBps(hi))
	}

	a.println()
	if res.Interrupted {
		a.println(a.paint(term.Yellow, "  Stopped – the result only covers the part read so far."))
	}
	size := cfg.Size - cfg.Size%cfg.BlockSize
	p.Row("Read", fmt.Sprintf("%s in %s", term.Bytes(float64(res.BytesRead)), term.Duration(res.Elapsed)))
	p.Row("Read errors", fmt.Sprint(len(res.Errors)))
	p.Row("Slow reads", fmt.Sprintf("%d  (> %d ms, longest %d ms)", len(res.Slow), cfg.Slow.Milliseconds(), res.Longest.Milliseconds()))
	if cfg.SolidState {
		p.Row("Speed dips", a.paint(term.Dim, "not evaluated on SSDs (speed varies normally)"))
	} else {
		p.Row("Speed dips", fmt.Sprint(len(res.Dips)))
		for _, dip := range res.Dips {
			p.Continue(a.paint(term.Yellow, fmt.Sprintf("at %s (%3.0f %%): %s instead of ≈ %s",
				term.Bytes(float64(dip.Offset)), float64(dip.Offset)*100/float64(size), term.MBps(dip.Rate), term.MBps(dip.Expected))))
		}
	}
	for i, e := range res.Errors {
		if i == 10 {
			p.Continue(fmt.Sprintf("… and %d more", len(res.Errors)-10))
			break
		}
		p.Continue(a.paint(term.Red, fmt.Sprintf("error at %s (byte %s): %v", term.Bytes(float64(e.Offset)), term.Thousands(e.Offset), e.Err)))
	}
	p.Row("Result", a.paint(term.Bold+report.LevelCode(res.Level), "● "+res.Level.String())+"  "+res.Verdict)
	a.println()
}
