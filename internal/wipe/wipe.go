// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package wipe overwrites a whole disk with zeros and checks the result by
// reading it back – NIST SP 800-88 "Clear" for hard disks. One pass is
// enough for today's drives; more passes do not add anything.
//
// The check reads the first and the last MiB and a number of random spots
// (or everything), and keeps a SHA-256 over all bytes it read, so a
// certificate can name exactly what was checked.
package wipe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"time"
)

// Disk is what a wipe needs of a raw device.
type Disk interface {
	io.ReaderAt
	io.WriterAt
}

// Sizes.
const (
	ChunkLen  = 4 << 20  // one write or full-verify read
	SampleLen = 64 << 10 // one sampled spot
	Edge      = 1 << 20  // the first and last MiB are always checked
	Samples   = 1000     // random spots by default
	MapCells  = 320
)

// Phase is where the wipe stands.
type Phase int

const (
	PhaseWrite Phase = iota
	PhaseVerify
)

func (p Phase) String() string { return [...]string{"write", "verify"}[p] }

// Config sets up a wipe.
type Config struct {
	Size    int64 // disk size, a multiple of 512
	Full    bool  // read everything back instead of samples
	Samples int   // random spots; 0 = Samples
	Seed    uint64
}

// Event reports progress.
type Event struct {
	Phase       Phase
	Done, Total int64 // bytes of this phase
	Rate        float64
	ETA         time.Duration
	Problems    int // spots that were not zero, or could not be written or read
	Cells       []byte
}

// Result is what a certificate states.
type Result struct {
	Size          int64
	Written       int64 // bytes overwritten
	WriteFailures int   // chunks that could not be written
	Checked       int64 // bytes read back
	Spots         int   // spots read back (chunks for a full check)
	NotZero       int   // spots that held anything but zeros
	Unreadable    int   // spots that could not be read
	Full          bool
	Seed          uint64 // places of the random spots
	Digest        string // SHA-256 over all bytes read back, in order
	Started       time.Time
	Elapsed       time.Duration
	Interrupted   bool
	Map           []byte // '+' written and checked, '~' written, '?' not yet, '-' problem
}

// Clean reports whether everything was overwritten and every checked spot is zero.
func (r *Result) Clean() bool {
	return !r.Interrupted && r.Written == r.Size && r.WriteFailures == 0 && r.NotZero == 0 && r.Unreadable == 0
}

// spots are the places a sampled check reads: the first and last MiB and
// n random 4 KiB-aligned spots, sorted.
func spots(size int64, n int, seed uint64) []int64 {
	var out []int64
	for off := int64(0); off < min(Edge, size); off += SampleLen {
		out = append(out, off)
	}
	for off := max(Edge, size-Edge) / SampleLen * SampleLen; off < size; off += SampleLen {
		out = append(out, off)
	}
	if size > SampleLen {
		r := rand.New(rand.NewPCG(seed, seed^0x5DEECE66D)) //nolint:gosec // G404: places to check, not secrets
		for range n {
			out = append(out, r.Int64N((size-SampleLen)/4096+1)*4096)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

type runner struct {
	ctx   context.Context
	d     Disk
	cfg   Config
	now   func() time.Time
	start time.Time
	emit  func(Event)
	res   *Result
	cells []byte
}

// Run wipes and checks. The result is returned also when stopped.
func Run(ctx context.Context, d Disk, cfg Config, now func() time.Time, progress func(Event)) (*Result, error) {
	if cfg.Size <= 0 || cfg.Size%512 != 0 {
		return nil, fmt.Errorf("disk size %d is not a multiple of 512", cfg.Size)
	}
	if cfg.Samples == 0 {
		cfg.Samples = Samples
	}
	if cfg.Seed == 0 {
		cfg.Seed = uint64(now().UnixNano()) | 1 //nolint:gosec // G115: any bits will do
	}
	rn := &runner{ctx: ctx, d: d, cfg: cfg, now: now, emit: progress, cells: bytes.Repeat([]byte{'?'}, MapCells)}
	rn.start = now()
	rn.res = &Result{Size: cfg.Size, Full: cfg.Full, Seed: cfg.Seed, Started: rn.start}
	err := rn.write()
	if err == nil {
		err = rn.verify()
	}
	rn.res.Elapsed = now().Sub(rn.start)
	rn.res.Map = rn.cells
	rn.res.Interrupted = errors.Is(err, context.Canceled)
	return rn.res, err
}

func (rn *runner) mark(off, n int64, c byte) {
	size := rn.cfg.Size
	for i := off * MapCells / size; i <= (off+n-1)*MapCells/size; i++ {
		if rn.cells[i] != '-' {
			rn.cells[i] = c
		}
	}
}

func (rn *runner) write() error {
	zeros := make([]byte, ChunkLen)
	for pos := int64(0); pos < rn.cfg.Size; {
		if err := rn.ctx.Err(); err != nil {
			return err
		}
		n := min(int64(ChunkLen), rn.cfg.Size-pos)
		if w, err := rn.d.WriteAt(zeros[:n], pos); err != nil || int64(w) != n {
			rn.res.WriteFailures++
			rn.mark(pos, n, '-')
		} else {
			rn.res.Written += n
			rn.mark(pos, n, '~')
		}
		pos += n
		rn.tick(PhaseWrite, pos, rn.cfg.Size)
	}
	return nil
}

func (rn *runner) verify() error {
	h := sha256.New()
	var places []int64
	length := int64(SampleLen)
	if rn.cfg.Full {
		length = ChunkLen
		for off := int64(0); off < rn.cfg.Size; off += ChunkLen {
			places = append(places, off)
		}
	} else {
		places = spots(rn.cfg.Size, rn.cfg.Samples, rn.cfg.Seed)
	}
	buf := make([]byte, length)
	total := int64(0)
	for _, off := range places {
		total += min(length, rn.cfg.Size-off)
	}
	done := int64(0)
	for _, off := range places {
		if err := rn.ctx.Err(); err != nil {
			return err
		}
		n := min(length, rn.cfg.Size-off)
		r, err := rn.d.ReadAt(buf[:n], off)
		rn.res.Spots++
		switch {
		case (err != nil && !errors.Is(err, io.EOF)) || int64(r) != n:
			rn.res.Unreadable++
			rn.mark(off, n, '-')
		case !allZero(buf[:n]):
			rn.res.NotZero++
			h.Write(buf[:n])
			rn.mark(off, n, '-')
		default:
			h.Write(buf[:n])
			rn.mark(off, n, '+')
		}
		rn.res.Checked += n
		done += n
		rn.tick(PhaseVerify, done, total)
	}
	rn.res.Digest = hex.EncodeToString(h.Sum(nil))
	return nil
}

func allZero(b []byte) bool {
	for len(b) >= 8 {
		if binary.LittleEndian.Uint64(b) != 0 {
			return false
		}
		b = b[8:]
	}
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func (rn *runner) tick(p Phase, done, total int64) {
	if rn.emit == nil {
		return
	}
	ev := Event{Phase: p, Done: done, Total: total, Cells: rn.cells,
		Problems: rn.res.WriteFailures + rn.res.NotZero + rn.res.Unreadable}
	if el := rn.now().Sub(rn.start); el > 0 && p == PhaseWrite {
		ev.Rate = float64(done) / el.Seconds()
		if ev.Rate > 0 {
			ev.ETA = time.Duration(float64(total-done) / ev.Rate * float64(time.Second))
		}
	}
	rn.emit(ev)
}
