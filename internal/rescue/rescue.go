// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package rescue copies a failing disk to an image, the way GNU ddrescue
// does: the readable parts first and fast, the damaged areas last and
// sector by sector, so a disk that may die any moment gives up as much
// data as possible. The disk is only read, never written.
//
// Where the rescue stands is kept in a Map (in ddrescue's mapfile format),
// so an interrupted rescue continues where it stopped – with smartdisk or
// with ddrescue itself.
package rescue

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/health"
)

// Phase is one pass over the disk.
type Phase int

const (
	// PhaseCopy reads forward in large blocks and skips ahead after an
	// error, so one damaged area does not hold up the healthy rest.
	PhaseCopy Phase = iota
	// PhaseReverse reads what was skipped, backwards, without skipping.
	PhaseReverse
	// PhaseScrape reads the failed blocks sector by sector.
	PhaseScrape
	// PhaseRetry reads the bad sectors again.
	PhaseRetry
	// PhaseFinished: nothing left to try.
	PhaseFinished
)

func (p Phase) String() string {
	switch p {
	case PhaseCopy:
		return "copy"
	case PhaseReverse:
		return "reverse"
	case PhaseScrape:
		return "scrape"
	case PhaseRetry:
		return "retry"
	}
	return "finished"
}

// ReadLen is the size of one read call in the copy passes.
const ReadLen = 1 << 20

// Config describes one rescue.
type Config struct {
	BlockSize int64 // logical block size; reads are aligned to it
	ReadLen   int   // bytes per read in the copy passes; 0 = ReadLen
	Retries   int   // extra passes over the bad sectors
	// MaxSkip limits how far the copy pass jumps after consecutive errors;
	// 0 = 1 % of the disk (at least ReadLen).
	MaxSkip int64
	// SaveEvery is how often the map is saved during a pass; 0 = 30 s.
	SaveEvery time.Duration
}

// Validate checks the parameters for a disk of the given size.
func (c Config) Validate(size int64) error {
	switch {
	case c.BlockSize <= 0 || c.BlockSize&(c.BlockSize-1) != 0:
		return fmt.Errorf("invalid block size %d", c.BlockSize)
	case size < c.BlockSize || size%c.BlockSize != 0:
		return fmt.Errorf("the disk size %d is not a multiple of the block size %d", size, c.BlockSize)
	case c.ReadLen < 0 || (c.ReadLen > 0 && int64(c.ReadLen)%c.BlockSize != 0):
		return fmt.Errorf("read length %d is not a multiple of the block size", c.ReadLen)
	case c.Retries < 0 || c.Retries > 100:
		return fmt.Errorf("retries must be between 0 and 100")
	case c.MaxSkip < 0:
		return errors.New("the maximum skip must not be negative")
	}
	return nil
}

// Event reports progress after every read.
type Event struct {
	Phase   Phase
	Pos     int64   // where the last read was
	Rescued int64   // bytes rescued so far (all passes, including earlier runs)
	Bad     int64   // bytes of bad sectors
	Pending int64   // bytes not tried yet or still to be scraped
	Total   int64   // disk size
	Rate    float64 // bytes per second rescued in this run
	ETA     time.Duration
	Errors  int // read errors in this run
	// Map is the live map; read it only during the callback.
	Map *Map
}

// Result is the outcome of a rescue run.
type Result struct {
	Size        int64
	Rescued     int64
	Bad         int64
	Pending     int64  // left untried (only when interrupted)
	BadAreas    []Area // where the bad sectors are
	Errors      int    // read errors in this run
	Elapsed     time.Duration
	Interrupted bool
}

// Complete reports whether every byte was either rescued or found bad.
func (r *Result) Complete() bool { return r.Pending == 0 }

// Verdict rates the rescue: GOOD when everything was copied, BAD when
// sectors stayed unreadable, UNKNOWN while it is unfinished.
func (r *Result) Verdict(bytes func(int64) string) (health.Level, string) {
	switch {
	case r.Bad > 0 && r.Complete():
		return health.Bad, bytes(r.Bad) + " could not be read – those sectors are zeros in the image"
	case !r.Complete():
		return health.Unknown, "not finished – run the same command again to continue"
	}
	return health.Good, "everything was rescued"
}

type runner struct {
	ctx   context.Context
	src   io.ReaderAt
	dst   io.WriterAt
	m     *Map
	cfg   Config
	now   func() time.Time
	save  func(*Map) error
	emit  func(Event)
	buf   []byte
	start time.Time
	// rescued in this run, for the rate
	gained   int64
	errors   int
	lastSave time.Time
}

// errWrite marks a failed write to the image: that ends the rescue (the
// destination is full or gone), unlike read errors, which are expected.
type errWrite struct{ err error }

func (e errWrite) Error() string { return "writing the image: " + e.err.Error() }
func (e errWrite) Unwrap() error { return e.err }

// Run continues the rescue described by m: it reads src, writes what it
// could read to dst at the same offset and updates m. save is called with
// the map regularly and at the end of every pass; a failing save ends the
// rescue. A canceled ctx stops it; the map then says where to continue.
// Errors returned are invalid parameters and failures of dst or save.
func Run(ctx context.Context, src io.ReaderAt, dst io.WriterAt, m *Map, cfg Config,
	now func() time.Time, save func(*Map) error, progress func(Event)) (*Result, error) {
	if err := cfg.Validate(m.Size); err != nil {
		return nil, err
	}
	if cfg.ReadLen == 0 {
		cfg.ReadLen = ReadLen
	}
	if cfg.MaxSkip == 0 {
		cfg.MaxSkip = max(m.Size/100, int64(cfg.ReadLen))
	}
	if cfg.SaveEvery == 0 {
		cfg.SaveEvery = 30 * time.Second
	}
	if now == nil {
		now = time.Now
	}
	if save == nil {
		save = func(*Map) error { return nil }
	}
	if progress == nil {
		progress = func(Event) {}
	}
	rn := &runner{ctx: ctx, src: src, dst: dst, m: m, cfg: cfg, now: now, save: save, emit: progress,
		buf: make([]byte, cfg.ReadLen)}
	rn.start = now()
	rn.lastSave = rn.start
	// A finished rescue run again tries its bad sectors once more.
	if m.Phase == PhaseFinished && cfg.Retries > 0 && m.Total(Bad) > 0 {
		m.Phase = PhaseRetry
	}

	err := rn.passes()
	res := &Result{
		Size: m.Size, Rescued: m.Total(Done), Bad: m.Total(Bad), Pending: m.Total(Untried, Failed),
		BadAreas: m.Find(Bad), Errors: rn.errors, Elapsed: now().Sub(rn.start),
	}
	var we errWrite
	switch {
	case errors.As(err, &we):
		_ = save(m) // keep what was rescued; the write error is what counts
		return res, err
	case err != nil && ctx.Err() == nil: // a failed save
		return res, err
	}
	res.Interrupted = err != nil
	if !res.Interrupted {
		m.Phase, m.Pos = PhaseFinished, 0
	}
	if serr := save(m); serr != nil {
		return res, serr
	}
	return res, nil
}

func (rn *runner) passes() error {
	steps := []struct {
		phase Phase
		run   func() error
	}{
		{PhaseCopy, rn.copyForward},
		{PhaseReverse, rn.copyBackward},
		{PhaseScrape, rn.scrape},
		{PhaseRetry, rn.retry},
	}
	for _, s := range steps {
		if s.phase < rn.m.Phase { // done in an earlier run
			continue
		}
		rn.m.Phase = s.phase
		if err := s.run(); err != nil {
			return err
		}
		if err := rn.save(rn.m); err != nil {
			return err
		}
		rn.lastSave = rn.now()
	}
	return nil
}

// read reads [pos, pos+n) and, if that worked, writes it to the image.
// ok is false for a read error; err is a write error or a canceled run.
func (rn *runner) read(pos, n int64) (ok bool, err error) {
	if err := rn.ctx.Err(); err != nil {
		return false, err
	}
	b := rn.buf[:n]
	got, rerr := rn.src.ReadAt(b, pos)
	// A full read that ends exactly at the end of the disk may come with io.EOF.
	if int64(got) != n || (rerr != nil && !errors.Is(rerr, io.EOF)) {
		rn.errors++
		return false, nil
	}
	if _, werr := rn.dst.WriteAt(b, pos); werr != nil {
		return false, errWrite{werr}
	}
	rn.gained += n
	return true, nil
}

// tick reports progress and saves the map now and then.
func (rn *runner) tick(pos int64) error {
	m := rn.m
	m.Pos = pos
	el := rn.now().Sub(rn.start)
	ev := Event{Phase: m.Phase, Pos: pos, Rescued: m.Total(Done), Bad: m.Total(Bad),
		Pending: m.Total(Untried, Failed), Total: m.Size, Errors: rn.errors, Map: m}
	if el > 0 {
		ev.Rate = float64(rn.gained) / el.Seconds()
	}
	if ev.Rate > 0 && (m.Phase == PhaseCopy || m.Phase == PhaseReverse) {
		ev.ETA = time.Duration(float64(m.Total(Untried)) / ev.Rate * float64(time.Second))
	}
	rn.emit(ev)
	if rn.now().Sub(rn.lastSave) >= rn.cfg.SaveEvery {
		rn.lastSave = rn.now()
		return rn.save(m)
	}
	return nil
}

// copyForward reads the untried areas front to back in ReadLen blocks.
// After a failed block it jumps ahead – twice as far after each further
// failure – and leaves the gap for the reverse pass.
func (rn *runner) copyForward() error {
	step := int64(rn.cfg.ReadLen)
	skip := int64(0)
	for {
		area, ok := rn.nextUntried(rn.m.Pos)
		if !ok {
			return nil
		}
		pos := max(area.Pos, rn.m.Pos)
		n := min(step-pos%step, area.End()-pos) // stay aligned to ReadLen
		good, err := rn.read(pos, n)
		if err != nil {
			return err
		}
		next := pos + n
		if good {
			rn.m.Set(pos, n, Done)
			skip = 0
		} else {
			rn.m.Set(pos, n, Failed)
			skip = min(max(2*skip, step), rn.cfg.MaxSkip)
			next = min(alignDown(next+skip, rn.cfg.BlockSize), rn.m.Size)
		}
		if err := rn.tick(next); err != nil {
			return err
		}
	}
}

// nextUntried is the first untried area that ends after from.
func (rn *runner) nextUntried(from int64) (Area, bool) {
	for _, a := range rn.m.Areas {
		if a.Status == Untried && a.End() > from {
			return a, true
		}
	}
	return Area{}, false
}

// copyBackward reads what the forward pass skipped, back to front.
func (rn *runner) copyBackward() error {
	step := int64(rn.cfg.ReadLen)
	for {
		areas := rn.m.Find(Untried)
		if len(areas) == 0 {
			return nil
		}
		a := areas[len(areas)-1]
		end := a.End()
		start := max(a.Pos, end-((end-1)%step+1)) // aligned to ReadLen from below
		good, err := rn.read(start, end-start)
		if err != nil {
			return err
		}
		if good {
			rn.m.Set(start, end-start, Done)
		} else {
			rn.m.Set(start, end-start, Failed)
		}
		if err := rn.tick(start); err != nil {
			return err
		}
	}
}

// scrape reads the failed blocks one sector at a time.
func (rn *runner) scrape() error {
	return rn.sectors(Failed)
}

// retry reads the bad sectors again, Retries times.
func (rn *runner) retry() error {
	for i := 0; i < rn.cfg.Retries; i++ {
		if err := rn.sectors(Bad); err != nil {
			return err
		}
	}
	return nil
}

// sectors reads every sector of the areas with this status once.
func (rn *runner) sectors(s Status) error {
	bs := rn.cfg.BlockSize
	for _, a := range rn.m.Find(s) {
		for pos := a.Pos; pos < a.End(); pos += bs {
			good, err := rn.read(pos, bs)
			if err != nil {
				return err
			}
			if good {
				rn.m.Set(pos, bs, Done)
			} else {
				rn.m.Set(pos, bs, Bad)
			}
			if err := rn.tick(pos + bs); err != nil {
				return err
			}
		}
	}
	return nil
}

func alignDown(v, a int64) int64 { return v - v%a }
