// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"
)

const blockLen = 4 << 20 // bytes per read call

type ioErr struct {
	off int64
	err error
}

// scan accumulates the results of a read test.
type scan struct {
	bytes     int64
	busy      time.Duration // time spent inside ReadAt
	errs      []ioErr
	slow      []int64 // offsets of blocks slower than slowLimit
	maxLat    time.Duration
	slowLimit time.Duration
}

func (s *scan) readRange(ctx context.Context, f *os.File, off, length int64, buf []byte, tick func(done int64)) error {
	end := off + length
	for pos := off; pos < end; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := int64(len(buf))
		if end-pos < n {
			n = end - pos
		}
		t0 := time.Now()
		got, err := f.ReadAt(buf[:n], pos)
		lat := time.Since(t0)
		s.busy += lat
		if lat > s.maxLat {
			s.maxLat = lat
		}
		if lat > s.slowLimit {
			s.slow = append(s.slow, pos)
		}
		if err != nil && !(errors.Is(err, io.EOF) && int64(got) == n) {
			s.errs = append(s.errs, ioErr{pos, err})
		}
		s.bytes += n
		pos += n
		if tick != nil {
			tick(pos - off)
		}
	}
	return nil
}

type progress struct {
	on   bool
	last time.Time
}

func (p *progress) show(force bool, format string, a ...any) {
	if !p.on || (!force && time.Since(p.last) < 250*time.Millisecond) {
		return
	}
	p.last = time.Now()
	fmt.Fprintf(os.Stderr, "\r\033[K"+format, a...)
}

func (p *progress) clear() {
	if p.on {
		fmt.Fprint(os.Stderr, "\r\033[K")
	}
}

func alignDown(v, a int64) int64 { return v - v%a }

// parseInterspersed lets flags follow positional arguments (`test disk4 -full`).
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if len(a) > 1 && a[0] == '-' {
			flags = append(flags, a)
			name := a[1:]
			if len(name) > 0 && name[0] == '-' {
				name = name[1:]
			}
			if eq := indexByte(name, '='); eq >= 0 {
				continue
			}
			if f := fs.Lookup(name); f != nil {
				if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); !(ok && bf.IsBoolFlag()) && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	return pos, fs.Parse(flags)
}

func indexByte(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			return i
		}
	}
	return -1
}

func cmdTest(args []string) int {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	samples := fs.Int("samples", 120, "number of samples spread across the whole disk")
	chunk := fs.Int("chunk", 128, "MiB per sample")
	seq := fs.Int("seq", 4, "GiB read sequentially at the start and at the end")
	full := fs.Bool("full", false, "read the entire disk (takes many hours on large HDDs)")
	slowMs := fs.Int("slow", 500, "reads slower than this many ms count as slow")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: sudo smartdisk test [<disk>] [-full] [-samples N] [-chunk MiB] [-seq GiB] [-slow ms]")
		fs.PrintDefaults()
	}
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 1 || (len(pos) == 0 && !interactive()) {
		fs.Usage()
		return 2
	}
	if os.Geteuid() != 0 {
		target := strings.Join(pos, " ")
		fmt.Fprintf(os.Stderr, "The read test needs root privileges for raw device access:\n  sudo %s %s\n",
			os.Args[0], strings.TrimSpace("test "+target))
		return 1
	}
	var d *Disk
	if len(pos) == 0 {
		chosen, err := pickDisks(false)
		if errors.Is(err, errQuit) {
			return 0
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 1
		}
		d = chosen[0]
	} else {
		var err error
		if d, err = getDisk(pos[0]); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 1
		}
	}
	if *samples < 2 || *chunk < 1 || *seq < 0 {
		fmt.Fprintln(os.Stderr, "Error: invalid parameters")
		return 2
	}

	f, err := os.OpenFile("/dev/r"+d.ID, os.O_RDONLY, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error opening the device:", err)
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) {
			fmt.Fprintln(os.Stderr, "macOS protects raw access to this disk even for root. Give your terminal app\n"+
				"Full Disk Access (System Settings → Privacy & Security → Full Disk Access) and try again.")
		}
		return 1
	}
	defer f.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	bs := d.BlockSize
	size := alignDown(d.Size, bs)
	buf := make([]byte, blockLen)
	sc := &scan{slowLimit: time.Duration(*slowMs) * time.Millisecond}
	pr := &progress{on: isTerminal(os.Stderr)}
	start := time.Now()

	header(fmt.Sprintf("Read test %s · %s · %s", d.ID, d.Model, humanBytes(float64(d.Size))))
	fmt.Println(col(cDim, "  Read-only – nothing is written to the disk. Press Ctrl-C to stop."))
	fmt.Println()

	var rates []float64
	var ratePos []int64 // disk offset each rate was measured at
	var runErr error

	timed := func(label string, off, length int64) {
		if runErr != nil || length <= 0 {
			return
		}
		busy0 := sc.busy
		runErr = sc.readRange(ctx, f, off, length, buf, func(done int64) {
			el := (sc.busy - busy0).Seconds()
			pr.show(false, "  %s: %3.0f %%  %s", label, float64(done)*100/float64(length), mbps(float64(done)/max(el, 1e-9)))
		})
		pr.clear()
		if runErr == nil {
			fmt.Printf("  %s %s\n", pad(label, 26), mbps(float64(length)/(sc.busy-busy0).Seconds()))
		}
	}

	if *full {
		// Whole-surface scan with ETA and per-percent speed profile.
		var minR, maxR float64
		bucket := size / 100
		lastPos, lastBusy := int64(0), time.Duration(0)
		runErr = sc.readRange(ctx, f, 0, size, buf, func(done int64) {
			if done-lastPos >= bucket || done == size {
				r := float64(done-lastPos) / (sc.busy - lastBusy).Seconds()
				rates = append(rates, r)
				ratePos = append(ratePos, lastPos)
				if minR == 0 || r < minR {
					minR = r
				}
				if r > maxR {
					maxR = r
				}
				lastPos, lastBusy = done, sc.busy
			}
			el := time.Since(start)
			eta := time.Duration(float64(el) * float64(size-done) / float64(done))
			pr.show(false, "  Full scan: %5.1f %%  %s  remaining ≈ %s  errors: %d  slow: %d",
				float64(done)*100/float64(size), mbps(float64(done)/sc.busy.Seconds()), fmtDur(eta), len(sc.errs), len(sc.slow))
		})
		pr.clear()
		if runErr == nil {
			fmt.Printf("  %s avg %s  (min %s, max %s)\n", pad("Full scan", 26), mbps(float64(sc.bytes)/sc.busy.Seconds()), mbps(minR), mbps(maxR))
		}
	} else {
		seqBytes := min(int64(*seq)<<30, size/2)
		timed("Sequential, start", 0, alignDown(seqBytes, bs))
		timed("Sequential, end", alignDown(size-seqBytes, bs), size-alignDown(size-seqBytes, bs))

		chunkBytes := min(int64(*chunk)<<20, size)
		n := *samples
		for i := 0; i < n && runErr == nil; i++ {
			off := alignDown((size-chunkBytes)*int64(i)/int64(n-1), bs)
			busy0 := sc.busy
			runErr = sc.readRange(ctx, f, off, chunkBytes, buf, nil)
			if runErr == nil {
				rates = append(rates, float64(chunkBytes)/(sc.busy-busy0).Seconds())
				ratePos = append(ratePos, off)
			}
			pr.show(true, "  Samples: %d/%d  (position %3.0f %%)  errors: %d", i+1, n, float64(off)*100/float64(size), len(sc.errs))
		}
		pr.clear()
		if len(rates) > 0 {
			sorted := append([]float64(nil), rates...)
			sort.Float64s(sorted)
			sum := 0.0
			for _, r := range rates {
				sum += r
			}
			fmt.Printf("  %s avg %s  (min %s, max %s)\n", pad(fmt.Sprintf("%d samples × %d MiB", len(rates), *chunk), 26),
				mbps(sum/float64(len(rates))), mbps(sorted[0]), mbps(sorted[len(sorted)-1]))
		}
	}

	// A sample much slower than both neighbours points at retries/weak areas;
	// the normal outer→inner slowdown of HDDs is gradual and is not flagged.
	// SSD read speed legitimately varies (trimmed/empty areas read faster),
	// so dips are only evaluated on spinning disks.
	ssd := d.SolidState != nil && *d.SolidState
	var dips []int
	for i := 1; i+1 < len(rates) && !ssd; i++ {
		if rates[i] < 0.6*(rates[i-1]+rates[i+1])/2 {
			dips = append(dips, i)
		}
	}

	fmt.Println()
	interrupted := errors.Is(runErr, context.Canceled)
	if interrupted {
		fmt.Println(col(cYellow, "  Stopped – the result only covers the part read so far."))
	}
	row("Read", fmt.Sprintf("%s in %s", humanBytes(float64(sc.bytes)), fmtDur(time.Since(start))))
	row("Read errors", fmt.Sprint(len(sc.errs)))
	row("Slow reads", fmt.Sprintf("%d  (> %d ms, longest %d ms)", len(sc.slow), *slowMs, sc.maxLat.Milliseconds()))
	if ssd {
		row("Speed dips", col(cDim, "not evaluated on SSDs (speed varies normally)"))
	} else {
		row("Speed dips", fmt.Sprint(len(dips)))
		for _, i := range dips {
			fmt.Printf("  %s%s\n", pad("", labelW), col(cYellow, fmt.Sprintf("at %s (%3.0f %%): %s instead of ≈ %s",
				humanBytes(float64(ratePos[i])), float64(ratePos[i])*100/float64(size), mbps(rates[i]), mbps((rates[i-1]+rates[i+1])/2))))
		}
	}
	for i, e := range sc.errs {
		if i == 10 {
			fmt.Printf("  %s… and %d more\n", pad("", labelW), len(sc.errs)-10)
			break
		}
		fmt.Printf("  %s%s\n", pad("", labelW), col(cRed, fmt.Sprintf("error at %s (byte %s): %v", humanBytes(float64(e.off)), thousands(e.off), e.err)))
	}

	lvl, verdict := LevelGood, "no read errors, consistent speed"
	if ssd {
		verdict = "no read errors, no slow reads"
	}
	switch {
	case len(sc.errs) > 0:
		lvl, verdict = LevelBad, "read errors found – do not use this disk for important data"
	case len(sc.slow) > 0 || len(dips) > 0:
		lvl, verdict = LevelCaution, "no errors, but noticeably slow areas (possibly weak sectors)"
	}
	row("Result", col(cBold+lvl.color(), "● "+lvl.label())+"  "+verdict)
	fmt.Println()

	if !interrupted && runErr == nil {
		rt := &ReadTestResult{
			Mode: "samples", BytesRead: sc.bytes, DiskBytes: d.Size, ReadErrors: len(sc.errs), SlowReads: len(sc.slow),
			SlowThresholdMs: *slowMs, LongestReadMs: sc.maxLat.Milliseconds(),
			DurationS: int64(time.Since(start).Seconds()), Result: lvl.label(), Verdict: verdict,
		}
		if *full {
			rt.Mode = "full"
		} else {
			rt.Samples, rt.SampleMiB = *samples, *chunk
		}
		if sc.busy > 0 {
			rt.AvgMBps = round1(float64(sc.bytes) / sc.busy.Seconds() / 1e6)
		}
		if len(rates) > 0 {
			lo, hi := rates[0], rates[0]
			for _, r := range rates {
				lo, hi = min(lo, r), max(hi, r)
			}
			rt.MinMBps, rt.MaxMBps = round1(lo/1e6), round1(hi/1e6)
		}
		if !ssd {
			rt.SpeedDips = ptr(len(dips))
		}
		f.Close()
		offerTestUpload(d, rt)
	}

	if lvl == LevelBad {
		return 3
	}
	if interrupted {
		return 130
	}
	return 0
}

// ReadTestResult is the summary of a read test as stored in the cloud.
type ReadTestResult struct {
	Mode            string  `json:"mode"` // "samples" or "full"
	BytesRead       int64   `json:"bytes_read"`
	DiskBytes       int64   `json:"disk_bytes"`
	Samples         int     `json:"samples,omitempty"`
	SampleMiB       int     `json:"sample_mib,omitempty"`
	ReadErrors      int     `json:"read_errors"`
	SlowReads       int     `json:"slow_reads"`
	SlowThresholdMs int     `json:"slow_threshold_ms"`
	SpeedDips       *int    `json:"speed_dips,omitempty"` // not evaluated on SSDs
	AvgMBps         float64 `json:"avg_mb_s"`
	MinMBps         float64 `json:"min_mb_s"`
	MaxMBps         float64 `json:"max_mb_s"`
	LongestReadMs   int64   `json:"longest_read_ms"`
	DurationS       int64   `json:"duration_s"`
	Result          string  `json:"result"` // GOOD, CAUTION, BAD
	Verdict         string  `json:"verdict"`
}

func round1(v float64) float64 { return float64(int64(v*10+0.5)) / 10 }
