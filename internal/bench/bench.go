// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package bench measures how fast a disk reads and writes: sequentially in
// 1 MiB blocks and randomly in 4 KiB blocks, one request at a time.
//
// The read tests run on the raw device and never write. The write tests run
// in a scratch file the caller provides (opened without the system's cache),
// so no data on the disk is touched. Each test runs for a fixed time; the
// clock and the random source are injected, so every decision is tested.
package bench

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"time"
)

// Test is one of the four measurements.
type Test string

const (
	SeqRead   Test = "seq-read"
	RandRead  Test = "rand-read"
	SeqWrite  Test = "seq-write"
	RandWrite Test = "rand-write"
)

// Title is the label shown to users.
func (t Test) Title() string {
	switch t {
	case SeqRead:
		return "Sequential read"
	case RandRead:
		return "Random read 4K"
	case SeqWrite:
		return "Sequential write"
	}
	return "Random write 4K"
}

// Scratch is the file the write tests use.
type Scratch interface {
	io.ReaderAt
	io.WriterAt
}

const (
	// SeqBlock is the size of one sequential request.
	SeqBlock = 1 << 20
	// RandBlock is the size of one random request (larger on disks with larger sectors).
	RandBlock = 4 << 10
)

// Config describes one benchmark.
type Config struct {
	Size      int64         // disk size in bytes (read tests)
	BlockSize int64         // logical block size; reads are aligned to it
	Duration  time.Duration // per test
	FileSize  int64         // scratch file size; 0 = no write tests
}

// Defaults are the CLI defaults.
var Defaults = Config{Duration: 5 * time.Second, FileSize: 1 << 30}

// Validate checks the parameters.
func (c Config) Validate() error {
	switch {
	case c.BlockSize <= 0 || c.BlockSize&(c.BlockSize-1) != 0 || c.BlockSize > SeqBlock:
		return fmt.Errorf("invalid block size %d", c.BlockSize)
	case c.Size < SeqBlock:
		return fmt.Errorf("disk too small (%d bytes)", c.Size)
	case c.Duration <= 0:
		return errors.New("the test time must be positive")
	case c.FileSize != 0 && c.FileSize < SeqBlock:
		return fmt.Errorf("scratch file too small (%d bytes)", c.FileSize)
	}
	return nil
}

// Measure is the result of one test.
type Measure struct {
	Test       Test
	Bytes      int64
	Ops        int
	Elapsed    time.Duration
	MaxLatency time.Duration
	Err        error // the test stopped early on this error
}

// BytesPerSecond is the throughput, 0 without measured time.
func (m Measure) BytesPerSecond() float64 {
	if m.Elapsed <= 0 {
		return 0
	}
	return float64(m.Bytes) / m.Elapsed.Seconds()
}

// IOPS is requests per second.
func (m Measure) IOPS() float64 {
	if m.Elapsed <= 0 {
		return 0
	}
	return float64(m.Ops) / m.Elapsed.Seconds()
}

// AvgLatency is the mean time per request.
func (m Measure) AvgLatency() time.Duration {
	if m.Ops == 0 {
		return 0
	}
	return m.Elapsed / time.Duration(m.Ops)
}

// Result holds the tests that ran, in order.
type Result struct {
	Tests       []Measure
	Interrupted bool
}

// Get returns a test's measure.
func (r *Result) Get(t Test) (Measure, bool) {
	i := slices.IndexFunc(r.Tests, func(m Measure) bool { return m.Test == t })
	if i < 0 {
		return Measure{}, false
	}
	return r.Tests[i], true
}

// Event reports progress within a test.
type Event struct {
	Test           Test
	Index, Count   int     // test number (0-based) and number of tests
	Fraction       float64 // of this test's time
	BytesPerSecond float64 // so far in this test
}

// Run runs the read tests on dev and, with a scratch file, the write tests.
func Run(ctx context.Context, dev io.ReaderAt, scratch Scratch, cfg Config, now func() time.Time,
	rnd *rand.Rand, progress func(Event)) (*Result, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	tests := []Test{SeqRead, RandRead}
	if scratch != nil && cfg.FileSize > 0 {
		tests = append(tests, SeqWrite, RandWrite)
	}
	rb := max(int64(RandBlock), cfg.BlockSize)
	buf := make([]byte, SeqBlock)
	data := make([]byte, SeqBlock) // incompressible, so compressing SSDs cannot cheat
	for i := range data {
		data[i] = byte(rnd.Uint32() & 0xFF) //nolint:gosec // G115: masked to a byte
	}
	var written int64 // how far the sequential write filled the scratch file

	r := &Result{}
	for i, t := range tests {
		run := runner{ctx: ctx, now: now, cfg: cfg, m: Measure{Test: t}, progress: func(f, bps float64) {
			if progress != nil {
				progress(Event{Test: t, Index: i, Count: len(tests), Fraction: f, BytesPerSecond: bps})
			}
		}}
		switch t {
		case SeqRead:
			span := cfg.Size - cfg.Size%SeqBlock
			var off int64
			run.loop(func() (int, error) {
				n, err := dev.ReadAt(buf, off)
				off = (off + SeqBlock) % span
				return n, err
			})
		case RandRead:
			blocks := cfg.Size / rb
			run.loop(func() (int, error) {
				return dev.ReadAt(buf[:rb], rnd.Int64N(blocks)*rb)
			})
		case SeqWrite:
			span := cfg.FileSize - cfg.FileSize%SeqBlock
			var off int64
			run.loop(func() (int, error) {
				n, err := scratch.WriteAt(data, off)
				if err == nil {
					written = max(written, off+SeqBlock)
				}
				off = (off + SeqBlock) % span
				return n, err
			})
		case RandWrite:
			blocks := written / rb
			if blocks == 0 {
				run.m.Err = errors.New("the sequential write wrote nothing to write into")
				break
			}
			run.loop(func() (int, error) {
				o := rnd.Int64N(blocks) * rb
				return scratch.WriteAt(data[o%SeqBlock:][:rb], o)
			})
		}
		r.Tests = append(r.Tests, run.m)
		if ctx.Err() != nil {
			r.Interrupted = true
			break
		}
	}
	return r, nil
}

type runner struct {
	ctx      context.Context
	now      func() time.Time
	cfg      Config
	m        Measure
	progress func(fraction, bytesPerSecond float64)
}

// loop calls op until the test time is over, an error occurs or the context ends.
func (r *runner) loop(op func() (int, error)) {
	start := r.now()
	for r.ctx.Err() == nil {
		t0 := r.now()
		n, err := op()
		t1 := r.now()
		r.m.MaxLatency = max(r.m.MaxLatency, t1.Sub(t0))
		r.m.Elapsed = t1.Sub(start)
		if err != nil {
			r.m.Err = err
			return
		}
		r.m.Bytes += int64(n)
		r.m.Ops++
		r.progress(min(1, r.m.Elapsed.Seconds()/r.cfg.Duration.Seconds()), r.m.BytesPerSecond())
		if r.m.Elapsed >= r.cfg.Duration {
			return
		}
	}
}

// Interface is the practical limit of a USB connection, from IOKit's
// "Device Speed" code; ok is false when it does not limit a disk.
func Interface(usbSpeed int) (name string, bytesPerSecond float64, ok bool) {
	switch usbSpeed {
	case 0, 1:
		return "USB 1.1", 1e6, true
	case 2:
		return "USB 2.0", 42e6, true
	case 3:
		return "USB 5 Gbit/s", 450e6, true
	case 4:
		return "USB 10 Gbit/s", 1050e6, true
	case 5:
		return "USB 20 Gbit/s", 2000e6, true
	}
	return "", 0, false
}

// Bottleneck says when the connection, not the drive, sets the speed: the
// sequential read reaches 80 % of what the connection carries.
func Bottleneck(usbSpeed int, seqRead float64) string {
	name, limit, ok := Interface(usbSpeed)
	if !ok || seqRead < 0.8*limit {
		return ""
	}
	if usbSpeed <= 2 {
		return fmt.Sprintf("limited by the %s connection – a faster port or cable would make this drive faster", name)
	}
	return fmt.Sprintf("about as fast as the %s connection allows", name)
}
