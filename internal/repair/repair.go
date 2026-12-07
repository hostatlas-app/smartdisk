// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package repair gets a drive to deal with its unreadable sectors.
//
// A sector the drive cannot read is "pending": the drive waits for it to be
// written, then either finds it fine again or replaces it with a spare. Its
// contents are lost either way. Repair reads the given ranges, narrows each
// failed read down to Unit-sized pieces, reads those again, and writes only
// the pieces that still fail: their unreadable sectors as zeros, their
// readable sectors with their own contents. Then it reads them back.
//
// Nothing that can be read is changed. The caller makes sure nothing else
// writes to the disk meanwhile (volumes unmounted).
package repair

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// Disk is what repair needs of a raw device.
type Disk interface {
	io.ReaderAt
	io.WriterAt
}

// Range is [Start, End) in bytes.
type Range struct{ Start, End int64 }

func (r Range) size() int64 { return r.End - r.Start }

// Config sets up a repair.
type Config struct {
	Size      int64   // disk size
	BlockSize int64   // logical sector size: the smallest readable piece
	Ranges    []Range // nil = the whole disk
	Retries   int     // further reads of a failed unit before it is written; 0 = Retries
	MaxBad    int     // stop after this many units that need a write; 0 = MaxBad
}

// Defaults.
const (
	// Unit is what is rewritten at once: a physical sector of today's
	// drives, so the drive never has to read a damaged sector to update
	// part of it.
	Unit    = 4096
	ReadLen = 1 << 20
	Retries = 3
	MaxBad  = 1000
)

// ErrTooMany stops a repair on a disk with more damage than is worth
// rewriting – it should be rescued instead.
var ErrTooMany = errors.New("too many unreadable sectors")

// Validate checks a configuration against the disk.
func (c *Config) Validate() error {
	switch {
	case c.BlockSize <= 0 || Unit%c.BlockSize != 0:
		return fmt.Errorf("block size %d does not divide %d", c.BlockSize, Unit)
	case c.Size <= 0 || c.Size%c.BlockSize != 0:
		return fmt.Errorf("disk size %d is not a multiple of the block size", c.Size)
	case c.Retries < 0 || c.MaxBad < 0:
		return errors.New("retries and the bad-sector limit must not be negative")
	}
	for _, r := range c.Ranges {
		if r.Start < 0 || r.End > c.Size || r.Start >= r.End {
			return fmt.Errorf("range %d–%d is outside the disk", r.Start, r.End)
		}
	}
	return nil
}

// Outcome of one unit that could not be read.
type Outcome int

const (
	Readable Outcome = iota // read on a further try – left alone
	Repaired                // written, and reads back
	Failed                  // written, but still unreadable, or the write failed
)

// Spot is a unit that failed to read.
type Spot struct {
	Offset   int64
	Outcome  Outcome
	Unread   int   // logical sectors that could not be read and became zeros
	WriteErr error // the write itself failed
}

// Event reports progress.
type Event struct {
	Done, Total int64 // bytes checked of the ranges
	Repaired    int
	Failed      int
	Readable    int
	Rate        float64 // bytes per second
	ETA         time.Duration
}

// Result is the outcome of a repair.
type Result struct {
	Checked     int64 // bytes read
	Total       int64
	Spots       []Spot
	Elapsed     time.Duration
	Interrupted bool
}

// Count returns how many spots had the outcome.
func (r *Result) Count(o Outcome) int {
	n := 0
	for _, s := range r.Spots {
		if s.Outcome == o {
			n++
		}
	}
	return n
}

type runner struct {
	ctx    context.Context
	d      Disk
	cfg    Config
	now    func() time.Time
	start  time.Time
	res    *Result
	emit   func(Event)
	bad    int // units that needed a write
	counts [3]int
}

// Run repairs the configured ranges. The result is returned also on errors.
func Run(ctx context.Context, d Disk, cfg Config, now func() time.Time, progress func(Event)) (*Result, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if cfg.Retries == 0 {
		cfg.Retries = Retries
	}
	if cfg.MaxBad == 0 {
		cfg.MaxBad = MaxBad
	}
	ranges := normalize(cfg.Ranges, cfg.Size)
	res := &Result{}
	for _, r := range ranges {
		res.Total += r.size()
	}
	rn := &runner{ctx: ctx, d: d, cfg: cfg, now: now, start: now(), res: res, emit: progress}
	err := rn.ranges(ranges)
	res.Elapsed = now().Sub(rn.start)
	if errors.Is(err, context.Canceled) {
		res.Interrupted = true
	}
	return res, err
}

// normalize aligns the ranges to whole units, sorts and merges them, so no
// unit is read or written twice.
func normalize(rs []Range, size int64) []Range {
	if len(rs) == 0 {
		return []Range{{0, size}}
	}
	aligned := make([]Range, 0, len(rs))
	for _, r := range rs {
		aligned = append(aligned, Range{r.Start - r.Start%Unit, min(size, (r.End+Unit-1)/Unit*Unit)})
	}
	for i := 1; i < len(aligned); i++ { // insertion sort: few ranges
		for j := i; j > 0 && aligned[j].Start < aligned[j-1].Start; j-- {
			aligned[j], aligned[j-1] = aligned[j-1], aligned[j]
		}
	}
	out := []Range{aligned[0]}
	for _, r := range aligned[1:] {
		if last := &out[len(out)-1]; r.Start <= last.End {
			last.End = max(last.End, r.End)
		} else {
			out = append(out, r)
		}
	}
	return out
}

func (rn *runner) ranges(rs []Range) error {
	buf := make([]byte, ReadLen)
	for _, r := range rs {
		for pos := r.Start; pos < r.End; {
			if err := rn.ctx.Err(); err != nil {
				return err
			}
			n := min(int64(ReadLen), r.End-pos)
			if !rn.reads(buf[:n], pos) {
				if err := rn.narrow(pos, n); err != nil {
					return err
				}
			}
			pos += n
			rn.res.Checked += n
			rn.tick()
		}
	}
	return nil
}

// reads tells whether p can be read whole at off.
func (rn *runner) reads(p []byte, off int64) bool {
	n, err := rn.d.ReadAt(p, off)
	return n == len(p) && (err == nil || errors.Is(err, io.EOF))
}

// narrow checks a failed read unit by unit (the last one may be shorter
// on a disk whose size is not a multiple of Unit).
func (rn *runner) narrow(off, n int64) error {
	for u := off; u < off+n; u += Unit {
		if err := rn.ctx.Err(); err != nil {
			return err
		}
		if err := rn.unit(u, min(Unit, off+n-u)); err != nil {
			return err
		}
	}
	return nil
}

// unit reads one unit again and again, and only if it keeps failing writes
// it: readable sectors with their contents, unreadable ones as zeros.
func (rn *runner) unit(off, size int64) error {
	buf := make([]byte, size)
	for try := range 1 + rn.cfg.Retries {
		if rn.reads(buf, off) {
			// Read at once: the failed read was elsewhere. After a failure:
			// a weak spot, but its data is intact.
			if try > 0 {
				rn.add(Spot{Offset: off, Outcome: Readable})
			}
			return nil
		}
	}
	if rn.bad >= rn.cfg.MaxBad {
		return fmt.Errorf("%w: more than %d places – make a rescue copy instead", ErrTooMany, rn.cfg.MaxBad)
	}
	rn.bad++
	spot := Spot{Offset: off}
	bs := rn.cfg.BlockSize
	for s := int64(0); s < size; s += bs {
		if !rn.reads(buf[s:s+bs], off+s) {
			clear(buf[s : s+bs])
			spot.Unread++
		}
	}
	if _, err := rn.d.WriteAt(buf, off); err != nil {
		spot.Outcome, spot.WriteErr = Failed, err
	} else if back := make([]byte, size); rn.reads(back, off) && bytes.Equal(back, buf) {
		spot.Outcome = Repaired
	} else {
		spot.Outcome = Failed
	}
	rn.add(spot)
	return nil
}

func (rn *runner) add(s Spot) {
	rn.res.Spots = append(rn.res.Spots, s)
	rn.counts[s.Outcome]++
}

func (rn *runner) tick() {
	if rn.emit == nil {
		return
	}
	el := rn.now().Sub(rn.start)
	ev := Event{Done: rn.res.Checked, Total: rn.res.Total, Readable: rn.counts[Readable],
		Repaired: rn.counts[Repaired], Failed: rn.counts[Failed]}
	if el > 0 {
		ev.Rate = float64(rn.res.Checked) / el.Seconds()
	}
	if ev.Rate > 0 {
		ev.ETA = time.Duration(float64(ev.Total-ev.Done) / ev.Rate * float64(time.Second))
	}
	rn.emit(ev)
}
