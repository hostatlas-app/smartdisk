// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package capacity finds out how much a USB stick or memory card really
// stores. Counterfeit ones report more than they have: writes beyond the
// real size are lost, or wrap around and overwrite the start.
//
// Every sector is written with a stamp – a marker, this run's seed and the
// sector's own position – followed by pseudo-random bytes derived from both,
// so a controller cannot compress or deduplicate it. Then everything is read
// back. A sector that holds its own stamp is real storage; one that holds
// another sector's stamp has been overwritten by a wrapped write; anything
// else is lost. The sectors that read back correctly are the real capacity.
//
// It overwrites the whole disk.
package capacity

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/health"
)

// Disk is what the test needs of a raw device.
type Disk interface {
	io.ReaderAt
	io.WriterAt
}

// Sector is the unit that is stamped.
const Sector = 512

// ChunkLen is the size of one read or write call.
const ChunkLen = 4 << 20

// Phase is where the test stands.
type Phase int

const (
	PhaseWrite Phase = iota
	PhaseVerify
)

func (p Phase) String() string { return [...]string{"write", "verify"}[p] }

// Config sets up a test.
type Config struct {
	Size int64  // disk size; a multiple of Sector
	Seed uint64 // makes this run's data unique; 0 is replaced
}

// Event reports progress.
type Event struct {
	Phase      Phase
	Done       int64 // bytes written or verified in this phase
	Total      int64
	Good       int64 // bytes verified correct so far
	Bad        int64 // bytes lost or overwritten so far
	Rate       float64
	ETA        time.Duration // for both phases together
	Cells      []byte        // overview, see Result.Map
	WriteFails int
}

// Result is the outcome.
type Result struct {
	Size        int64
	Good        int64 // stored and read back correctly: the real capacity
	Overwritten int64 // held another sector's stamp: wrapped writes
	Lost        int64 // unreadable, or neither its own nor another stamp
	Unchecked   int64 // not verified when stopped
	FirstBad    int64 // first sector that was not correct, -1 if none
	// Wrap is the distance at which writes came back (a sector at X held
	// the stamp of X+Wrap), 0 if none was seen.
	Wrap        int64
	WriteFails  int
	Written     int64
	Elapsed     time.Duration
	Interrupted bool
	// Map is an overview in MapCells cells: '+' correct, '-' holds a
	// problem, '~' written, not yet verified, '?' not written.
	Map []byte
}

// Usable is how much of the disk can be used without losing data: up to
// where writes wrap around, or up to the first problem, rounded down to
// whole MiB (0 if nothing is usable). A genuine disk is usable whole.
func (r *Result) Usable() int64 {
	u := r.Size
	switch {
	case r.Wrap > 0:
		u = r.Wrap
	case r.FirstBad >= 0:
		u = r.FirstBad
	case r.Interrupted:
		return 0
	}
	return u &^ (1<<20 - 1)
}

// MapCells is the length of Result.Map.
const MapCells = 320

// Verdict rates the result.
func (r *Result) Verdict(bytes func(int64) string) (health.Level, string) {
	switch {
	case r.Interrupted && r.Good+r.Unchecked == r.Size:
		return health.Unknown, fmt.Sprintf("stopped – %s of %s checked so far, all correct", bytes(r.Good), bytes(r.Size))
	case r.Interrupted:
		return health.Bad, fmt.Sprintf("stopped – but %s of the %s checked so far could not be read back correctly", bytes(r.Overwritten+r.Lost), bytes(r.Size-r.Unchecked))
	case r.Good == r.Size:
		return health.Good, fmt.Sprintf("genuine – all %s were written and read back correctly", bytes(r.Size))
	case r.Overwritten > 0 || r.Wrap > 0:
		return health.Bad, fmt.Sprintf("counterfeit – only %s of %s really exist; writes beyond that overwrite the start", bytes(r.Good), bytes(r.Size))
	}
	return health.Bad, fmt.Sprintf("only %s of %s could be stored and read back – %s are lost", bytes(r.Good), bytes(r.Size), bytes(r.Lost))
}

var magic = [4]byte{'S', 'M', 'D', 'K'}

// fill writes the stamped sectors of [off, off+len(p)) into p.
func fill(p []byte, off int64, seed uint64) {
	for s := 0; s < len(p); s += Sector {
		pos := off + int64(s)
		b := p[s : s+Sector]
		copy(b, magic[:])
		binary.LittleEndian.PutUint64(b[4:], seed)
		binary.LittleEndian.PutUint64(b[12:], uint64(pos)) //nolint:gosec // G115: disk offsets are non-negative
		x := seed ^ uint64(pos)*0x9E3779B97F4A7C15 | 1     //nolint:gosec // G115: as above
		for i := 24; i < Sector; i += 8 {
			x ^= x << 13
			x ^= x >> 7
			x ^= x << 17
			binary.LittleEndian.PutUint64(b[i:], x)
		}
	}
}

// Status of one verified sector.
type status int

const (
	ok      status = iota
	foreign        // another sector's stamp of this run
	lost
)

// check compares a read sector with what was written there.
func check(got, want []byte, pos int64, seed uint64) (status, int64) {
	if bytes.Equal(got, want) {
		return ok, 0
	}
	if bytes.Equal(got[:4], magic[:]) && binary.LittleEndian.Uint64(got[4:]) == seed {
		other := int64(binary.LittleEndian.Uint64(got[12:])) //nolint:gosec // G115: written by fill
		if other != pos {
			return foreign, other
		}
	}
	return lost, 0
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

// Run writes and verifies the whole disk. The result is returned also on
// errors (stopped).
func Run(ctx context.Context, d Disk, cfg Config, now func() time.Time, progress func(Event)) (*Result, error) {
	if cfg.Size <= 0 || cfg.Size%Sector != 0 {
		return nil, fmt.Errorf("disk size %d is not a multiple of %d", cfg.Size, Sector)
	}
	if cfg.Seed == 0 {
		cfg.Seed = uint64(now().UnixNano()) | 1 //nolint:gosec // G115: any bits will do
	}
	cells := bytes.Repeat([]byte{'?'}, MapCells)
	rn := &runner{ctx: ctx, d: d, cfg: cfg, now: now, start: now(), emit: progress, cells: cells,
		res: &Result{Size: cfg.Size, FirstBad: -1}}
	err := rn.write()
	if err == nil {
		err = rn.verify()
	}
	r := rn.res
	r.Elapsed = now().Sub(rn.start)
	r.Map = cells
	if errors.Is(err, context.Canceled) {
		r.Interrupted = true
		r.Unchecked = r.Size - r.Good - r.Overwritten - r.Lost
		return r, err
	}
	return r, err
}

func (rn *runner) cell(off int64) int {
	return int(off * MapCells / rn.cfg.Size)
}

func (rn *runner) mark(off, n int64, c byte) {
	for i := rn.cell(off); i <= rn.cell(off+n-1); i++ {
		// A problem anywhere in a cell shows; correct only replaces "written".
		if rn.cells[i] != '-' && (c != '+' || rn.cells[i] == '~') {
			rn.cells[i] = c
		}
	}
}

func (rn *runner) write() error {
	buf := make([]byte, ChunkLen)
	for pos := int64(0); pos < rn.cfg.Size; {
		if err := rn.ctx.Err(); err != nil {
			return err
		}
		n := min(int64(ChunkLen), rn.cfg.Size-pos)
		fill(buf[:n], pos, rn.cfg.Seed)
		// A device that refuses writes past its real size is caught when
		// reading back; the test goes on.
		if w, err := rn.d.WriteAt(buf[:n], pos); err != nil || int64(w) != n {
			rn.res.WriteFails++
		}
		pos += n
		rn.res.Written = pos
		rn.mark(pos-n, n, '~')
		rn.tick(PhaseWrite, pos)
	}
	return nil
}

func (rn *runner) verify() error {
	got := make([]byte, ChunkLen)
	want := make([]byte, ChunkLen)
	for pos := int64(0); pos < rn.cfg.Size; {
		if err := rn.ctx.Err(); err != nil {
			return err
		}
		n := min(int64(ChunkLen), rn.cfg.Size-pos)
		fill(want[:n], pos, rn.cfg.Seed)
		r, err := rn.d.ReadAt(got[:n], pos)
		if err != nil && !errors.Is(err, io.EOF) || int64(r) != n {
			// Unreadable: try it sector by sector, so one bad spot does
			// not cost the whole chunk.
			rn.sectors(got[:n], want[:n], pos)
		} else {
			rn.compare(got[:n], want[:n], pos)
		}
		pos += n
		rn.tick(PhaseVerify, pos)
	}
	return nil
}

func (rn *runner) sectors(got, want []byte, off int64) {
	for s := 0; s < len(got); s += Sector {
		if r, err := rn.d.ReadAt(got[s:s+Sector], off+int64(s)); (err != nil && !errors.Is(err, io.EOF)) || r != Sector {
			rn.count(off+int64(s), lost, 0)
			continue
		}
		rn.compare(got[s:s+Sector], want[s:s+Sector], off+int64(s))
	}
}

func (rn *runner) compare(got, want []byte, off int64) {
	if bytes.Equal(got, want) { // the common case, at once
		rn.res.Good += int64(len(got))
		rn.mark(off, int64(len(got)), '+')
		return
	}
	for s := 0; s < len(got); s += Sector {
		st, other := check(got[s:s+Sector], want[s:s+Sector], off+int64(s), rn.cfg.Seed)
		rn.count(off+int64(s), st, other)
	}
}

func (rn *runner) count(pos int64, st status, other int64) {
	r := rn.res
	switch st {
	case ok:
		r.Good += Sector
		rn.mark(pos, Sector, '+')
		return
	case foreign:
		r.Overwritten += Sector
		if d := other - pos; d > 0 && (r.Wrap == 0 || d < r.Wrap) {
			r.Wrap = d
		}
	case lost:
		r.Lost += Sector
	}
	if r.FirstBad < 0 {
		r.FirstBad = pos
	}
	rn.mark(pos, Sector, '-')
}

func (rn *runner) tick(p Phase, done int64) {
	if rn.emit == nil {
		return
	}
	ev := Event{Phase: p, Done: done, Total: rn.cfg.Size, Good: rn.res.Good,
		Bad: rn.res.Overwritten + rn.res.Lost, WriteFails: rn.res.WriteFails, Cells: rn.cells}
	if el := rn.now().Sub(rn.start); el > 0 {
		// Both phases move the same bytes; the rate is over both.
		all := done
		if p == PhaseVerify {
			all += rn.cfg.Size
		}
		ev.Rate = float64(all) / el.Seconds()
		if ev.Rate > 0 {
			ev.ETA = time.Duration(float64(2*rn.cfg.Size-all) / ev.Rate * float64(time.Second))
		}
	}
	rn.emit(ev)
}
