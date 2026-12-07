// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package readtest is the read-only surface test: it reads a disk either in
// samples spread across the surface (plus a sequential stretch at the start
// and the end) or completely, and looks for read errors, slow reads and speed
// dips. Nothing is ever written.
//
// The engine works on an io.ReaderAt with an injectable clock, so all of its
// decisions are tested with simulated disks.
package readtest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/health"
)

// ReadLen is the size of one read call.
const ReadLen = 4 << 20

// Config describes one read test.
type Config struct {
	Size       int64 // disk size in bytes
	BlockSize  int64 // logical block size; all reads are aligned to it
	Full       bool  // read the entire disk instead of samples
	Samples    int   // number of samples (≥ 2)
	ChunkMiB   int   // MiB per sample (≥ 1)
	SeqGiB     int   // GiB read sequentially at the start and the end (≥ 0)
	Slow       time.Duration
	SolidState bool // speed dips are not evaluated on SSDs
	ReadLen    int  // bytes per read call; 0 = ReadLen
}

// Defaults are the CLI defaults.
var Defaults = Config{Samples: 120, ChunkMiB: 128, SeqGiB: 4, Slow: 500 * time.Millisecond}

// Validate checks the parameters.
func (c Config) Validate() error {
	switch {
	case c.BlockSize <= 0 || c.BlockSize&(c.BlockSize-1) != 0:
		return fmt.Errorf("invalid block size %d", c.BlockSize)
	case c.Size < c.BlockSize:
		return fmt.Errorf("disk too small (%d bytes)", c.Size)
	case !c.Full && c.Samples < 2:
		return errors.New("at least 2 samples are needed")
	case !c.Full && c.ChunkMiB < 1:
		return errors.New("the sample size must be at least 1 MiB")
	case c.SeqGiB < 0:
		return errors.New("the sequential size must not be negative")
	case c.Slow <= 0:
		return errors.New("the slow-read threshold must be positive")
	case c.ReadLen < 0 || (c.ReadLen > 0 && int64(c.ReadLen)%c.BlockSize != 0):
		return fmt.Errorf("read length %d is not a multiple of the block size", c.ReadLen)
	}
	return nil
}

// Phase is the part of the test an Event belongs to.
type Phase int

const (
	PhaseSequential Phase = iota
	PhaseSamples
	PhaseFull
)

// Event reports progress.
type Event struct {
	Phase       Phase
	Label       string        // sequential section name
	Done, Total int64         // bytes of the current section / scan
	Rate        float64       // bytes per second: so far (section, scan) or of the finished sample
	Sample      int           // 1-based sample number (PhaseSamples)
	Samples     int           // number of samples
	Position    float64       // offset of the sample in percent of the disk
	ETA         time.Duration // remaining time (PhaseFull)
	Errors      int
	Slow        int
}

// ReadError is a failed read.
type ReadError struct {
	Offset int64
	Length int64 // bytes of the failed read; the bad sector is somewhere in it
	Err    error
}

// Section is a timed sequential stretch.
type Section struct {
	Label string
	Bytes int64
	Rate  float64 // bytes per second
}

// Dip is a sample much slower than both neighbors.
type Dip struct {
	Offset   int64
	Rate     float64
	Expected float64 // mean of the neighbors
}

// Result is the outcome of a read test.
type Result struct {
	Config      Config
	BytesRead   int64
	Busy        time.Duration // time spent inside ReadAt
	Elapsed     time.Duration // wall time
	Errors      []ReadError
	Slow        []int64 // offsets of reads slower than Config.Slow
	Longest     time.Duration
	Sections    []Section
	Rates       []float64 // per sample, or per 1 % of the disk in a full scan
	RateOffsets []int64
	Dips        []Dip // nil on SSDs
	Interrupted bool
	Level       health.Level
	Verdict     string
}

// rate is bytes per second, 0 when no time was measured.
func rate(bytes int64, d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return float64(bytes) / d.Seconds()
}

func alignDown(v, a int64) int64 { return v - v%a }

type runner struct {
	ctx  context.Context
	r    io.ReaderAt
	now  func() time.Time
	buf  []byte
	res  *Result
	emit func(Event)
}

// readRange reads [off, off+length) in ReadLen calls. tick is called after
// every call with the bytes done in this range.
func (rn *runner) readRange(off, length int64, tick func(done int64)) error {
	end := off + length
	for pos := off; pos < end; {
		if err := rn.ctx.Err(); err != nil {
			return err
		}
		n := min(int64(len(rn.buf)), end-pos)
		t0 := rn.now()
		got, err := rn.r.ReadAt(rn.buf[:n], pos)
		lat := rn.now().Sub(t0)
		res := rn.res
		res.Busy += lat
		res.Longest = max(res.Longest, lat)
		if lat > res.Config.Slow {
			res.Slow = append(res.Slow, pos)
		}
		switch {
		case err != nil && (!errors.Is(err, io.EOF) || int64(got) != n):
			res.Errors = append(res.Errors, ReadError{pos, n, err})
		case err == nil && int64(got) != n:
			res.Errors = append(res.Errors, ReadError{pos, n, io.ErrUnexpectedEOF})
		}
		res.BytesRead += n
		pos += n
		if tick != nil {
			tick(pos - off)
		}
	}
	return nil
}

// Run performs the read test. A canceled ctx stops it early; the result
// then covers the part read so far and has Interrupted set. The only errors
// returned are invalid configurations.
func Run(ctx context.Context, r io.ReaderAt, cfg Config, now func() time.Time, progress func(Event)) (*Result, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.ReadLen == 0 {
		cfg.ReadLen = ReadLen
	}
	if now == nil {
		now = time.Now
	}
	if progress == nil {
		progress = func(Event) {}
	}
	res := &Result{Config: cfg}
	rn := &runner{ctx: ctx, r: r, now: now, buf: make([]byte, cfg.ReadLen), res: res, emit: progress}
	start := now()
	size := alignDown(cfg.Size, cfg.BlockSize)

	var err error
	if cfg.Full {
		err = rn.full(size, start)
	} else {
		err = rn.samples(size)
	}
	res.Elapsed = now().Sub(start)
	res.Interrupted = err != nil
	res.evaluate()
	return res, nil
}

func (rn *runner) full(size int64, start time.Time) error {
	res := rn.res
	bucket := max(size/100, 1)
	lastPos, lastBusy := int64(0), time.Duration(0)
	return rn.readRange(0, size, func(done int64) {
		if done-lastPos >= bucket || done == size {
			res.Rates = append(res.Rates, rate(done-lastPos, res.Busy-lastBusy))
			res.RateOffsets = append(res.RateOffsets, lastPos)
			lastPos, lastBusy = done, res.Busy
		}
		el := rn.now().Sub(start)
		rn.emit(Event{
			Phase: PhaseFull, Done: done, Total: size, Rate: rate(done, res.Busy),
			ETA:    time.Duration(float64(el) * float64(size-done) / float64(done)),
			Errors: len(res.Errors), Slow: len(res.Slow),
		})
	})
}

func (rn *runner) samples(size int64) error {
	res, cfg := rn.res, rn.res.Config
	bs := cfg.BlockSize
	seqBytes := alignDown(min(int64(cfg.SeqGiB)<<30, size/2), bs)
	timed := func(label string, off, length int64) error {
		if length <= 0 {
			return nil
		}
		busy0 := res.Busy
		if err := rn.readRange(off, length, func(done int64) {
			rn.emit(Event{Phase: PhaseSequential, Label: label, Done: done, Total: length,
				Rate: rate(done, res.Busy-busy0), Errors: len(res.Errors), Slow: len(res.Slow)})
		}); err != nil {
			return err
		}
		res.Sections = append(res.Sections, Section{label, length, rate(length, res.Busy-busy0)})
		return nil
	}
	if err := timed("Sequential, start", 0, seqBytes); err != nil {
		return err
	}
	if err := timed("Sequential, end", size-seqBytes, seqBytes); err != nil {
		return err
	}

	chunk := alignDown(min(int64(cfg.ChunkMiB)<<20, size), bs)
	n := cfg.Samples
	for i := 0; i < n; i++ {
		off := alignDown((size-chunk)*int64(i)/int64(n-1), bs)
		busy0 := res.Busy
		if err := rn.readRange(off, chunk, nil); err != nil {
			return err
		}
		res.Rates = append(res.Rates, rate(chunk, res.Busy-busy0))
		res.RateOffsets = append(res.RateOffsets, off)
		rn.emit(Event{Phase: PhaseSamples, Sample: i + 1, Samples: n, Done: res.BytesRead,
			Rate:     res.Rates[len(res.Rates)-1], // this sample's speed, for live charts
			Position: float64(off) * 100 / float64(size), Errors: len(res.Errors), Slow: len(res.Slow)})
	}
	return nil
}

// DipFactor: a sample slower than this share of its neighbors' mean is a dip.
const DipFactor = 0.6

// evaluate finds speed dips and sets the verdict.
//
// A sample much slower than both neighbors points at retries or weak areas;
// the normal outer→inner slowdown of HDDs is gradual and is not flagged. SSD
// read speed legitimately varies (trimmed/empty areas read faster), so dips
// are only evaluated on spinning disks.
func (res *Result) evaluate() {
	if !res.Config.SolidState {
		res.Dips = []Dip{}
		for i := 1; i+1 < len(res.Rates); i++ {
			exp := (res.Rates[i-1] + res.Rates[i+1]) / 2
			if res.Rates[i] < DipFactor*exp {
				res.Dips = append(res.Dips, Dip{res.RateOffsets[i], res.Rates[i], exp})
			}
		}
	}
	res.Level, res.Verdict = health.Good, "no read errors, consistent speed"
	if res.Config.SolidState {
		res.Verdict = "no read errors, no slow reads"
	}
	switch {
	case len(res.Errors) > 0:
		res.Level, res.Verdict = health.Bad, "read errors found – do not use this disk for important data"
	case len(res.Slow) > 0 || len(res.Dips) > 0:
		res.Level, res.Verdict = health.Caution, "no errors, but noticeably slow areas (possibly weak sectors)"
	}
}

// AvgRate is the overall read speed in bytes per second.
func (res *Result) AvgRate() float64 { return rate(res.BytesRead, res.Busy) }

// SampleStats returns mean, min and max of the per-sample (or per-percent) rates.
func (res *Result) SampleStats() (mean, lo, hi float64) {
	if len(res.Rates) == 0 {
		return 0, 0, 0
	}
	sum := 0.0
	for _, r := range res.Rates {
		sum += r
	}
	return sum / float64(len(res.Rates)), slices.Min(res.Rates), slices.Max(res.Rates)
}

func round1(v float64) float64 { return float64(int64(v*10+0.5)) / 10 }

// Summary is the cloud form of a completed test (nil for an interrupted one,
// which must not be uploaded as if it covered the disk).
func (res *Result) Summary() *cloud.ReadTest {
	if res.Interrupted {
		return nil
	}
	cfg := res.Config
	rt := &cloud.ReadTest{
		Mode: "samples", BytesRead: res.BytesRead, DiskBytes: cfg.Size,
		ReadErrors: len(res.Errors), SlowReads: len(res.Slow), SlowThresholdMs: int(cfg.Slow.Milliseconds()),
		LongestReadMs: res.Longest.Milliseconds(), DurationS: int64(res.Elapsed.Seconds()),
		AvgMBps: round1(res.AvgRate() / 1e6), Result: res.Level.String(), Verdict: res.Verdict,
	}
	if cfg.Full {
		rt.Mode = "full"
	} else {
		rt.Samples, rt.SampleMiB = cfg.Samples, cfg.ChunkMiB
	}
	_, lo, hi := res.SampleStats()
	rt.MinMBps, rt.MaxMBps = round1(lo/1e6), round1(hi/1e6)
	if res.Dips != nil {
		n := len(res.Dips)
		rt.SpeedDips = &n
	}
	return rt
}
