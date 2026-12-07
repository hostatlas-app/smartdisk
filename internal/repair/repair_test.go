// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package repair

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

const bs = 512

// sickDisk is a disk with unreadable sectors. A write makes them readable
// (the drive reallocates them) unless they are stuck.
type sickDisk struct {
	data   []byte
	bad    map[int64]bool // sector offsets that cannot be read
	stuck  map[int64]bool // still unreadable after a write
	flaky  map[int64]int  // fail this many more reads
	werr   error
	writes []int64
	reads  int
}

func newSick(size int64) *sickDisk {
	d := &sickDisk{data: make([]byte, size), bad: map[int64]bool{}, stuck: map[int64]bool{}, flaky: map[int64]int{}}
	for i := range d.data {
		d.data[i] = byte(i/bs) | 1 // every sector non-zero and recognizable
	}
	return d
}

func (d *sickDisk) ReadAt(p []byte, off int64) (int, error) {
	d.reads++
	for s := off - off%bs; s < off+int64(len(p)); s += bs {
		if d.bad[s] {
			return 0, errors.New("input/output error")
		}
		if d.flaky[s] > 0 {
			d.flaky[s]--
			return 0, errors.New("input/output error")
		}
	}
	if off >= int64(len(d.data)) {
		return 0, io.EOF
	}
	return copy(p, d.data[off:]), nil
}

func (d *sickDisk) WriteAt(p []byte, off int64) (int, error) {
	d.writes = append(d.writes, off)
	if d.werr != nil {
		return 0, d.werr
	}
	copy(d.data[off:], p)
	for s := off; s < off+int64(len(p)); s += bs {
		if !d.stuck[s] {
			delete(d.bad, s)
		}
	}
	return len(p), nil
}

func clock() func() time.Time {
	t := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	return func() time.Time { t = t.Add(10 * time.Millisecond); return t }
}

func run(t *testing.T, d *sickDisk, cfg Config) (*Result, []Event, error) {
	t.Helper()
	var events []Event
	res, err := Run(context.Background(), d, cfg, clock(), func(e Event) { events = append(events, e) })
	return res, events, err
}

const MiB = 1 << 20

func TestOnlyUnreadableSectorsAreWritten(t *testing.T) {
	d := newSick(4 * MiB)
	before := bytes.Clone(d.data)
	d.bad[MiB+2*bs] = true // one sector in the unit at 1 MiB
	d.bad[3*MiB] = true    // two units in a row
	d.bad[3*MiB+Unit] = true
	res, events, err := run(t, d, Config{Size: 4 * MiB, BlockSize: bs})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Spots) != 3 || res.Count(Repaired) != 3 || res.Checked != 4*MiB || res.Total != 4*MiB || res.Interrupted {
		t.Fatalf("result %+v", res)
	}
	if res.Spots[0] != (Spot{Offset: MiB, Outcome: Repaired, Unread: 1}) {
		t.Errorf("spot %+v", res.Spots[0])
	}
	if want := []int64{MiB, 3 * MiB, 3*MiB + Unit}; !equal(d.writes, want) {
		t.Errorf("writes %v, want %v", d.writes, want)
	}
	// The unit at 1 MiB kept its 7 readable sectors; only the bad one is zeros.
	for s := int64(0); s < 4*MiB; s += bs {
		got, want := d.data[s:s+bs], before[s:s+bs]
		if s == MiB+2*bs || s == 3*MiB || s == 3*MiB+Unit {
			want = make([]byte, bs)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("sector at %d changed", s)
		}
	}
	if len(events) != 4 || events[3].Done != 4*MiB || events[3].Repaired != 3 || events[0].Rate <= 0 || events[0].ETA <= 0 {
		t.Errorf("events %+v", events)
	}
}

func equal(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestWeakAndStuckSectors(t *testing.T) {
	d := newSick(3 * MiB)
	d.flaky[0] = 2    // fails the big read and the first unit read, then reads
	d.bad[MiB] = true // stays unreadable after the write
	d.stuck[MiB] = true
	d.flaky[2*MiB+Unit] = 1 // only the big read fails – the unit itself reads at once
	res, _, err := run(t, d, Config{Size: 3 * MiB, BlockSize: bs})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Spots) != 2 || res.Spots[0] != (Spot{Offset: 0, Outcome: Readable}) ||
		res.Spots[1].Outcome != Failed || res.Spots[1].Unread != 1 || res.Spots[1].WriteErr != nil {
		t.Errorf("spots %+v", res.Spots)
	}
	if !equal(d.writes, []int64{MiB}) {
		t.Errorf("writes %v – the weak unit must not be written", d.writes)
	}
}

func TestFailedWrites(t *testing.T) {
	d := newSick(MiB)
	d.bad[0] = true
	d.werr = errors.New("write protected")
	res, _, err := run(t, d, Config{Size: MiB, BlockSize: bs})
	if err != nil || len(res.Spots) != 1 || res.Spots[0].Outcome != Failed || !errors.Is(res.Spots[0].WriteErr, d.werr) {
		t.Errorf("%v %+v", err, res.Spots)
	}
}

func TestRetriesBeforeWriting(t *testing.T) {
	d := newSick(MiB)
	d.flaky[0] = 4 // big read + 3 unit reads fail, the 4th try reads
	res, _, _ := run(t, d, Config{Size: MiB, BlockSize: bs, Retries: 3})
	if len(d.writes) != 0 || res.Count(Readable) != 1 {
		t.Errorf("default retries: writes %v spots %+v", d.writes, res.Spots)
	}
	d = newSick(MiB)
	d.flaky[0] = 3 // with one retry it is written – and its data was read in the sector pass
	res, _, _ = run(t, d, Config{Size: MiB, BlockSize: bs, Retries: 1})
	if !equal(d.writes, []int64{0}) || res.Spots[0].Unread != 0 || res.Spots[0].Outcome != Repaired {
		t.Errorf("one retry: writes %v spots %+v", d.writes, res.Spots)
	}
}

func TestRangesAreAlignedAndMerged(t *testing.T) {
	got := normalize([]Range{{5 * MiB, 6 * MiB}, {100, 200}, {Unit + 1, 3 * Unit}, {5*MiB + 10, 7 * MiB}}, 8*MiB)
	if len(got) != 2 || got[0] != (Range{0, 3 * Unit}) || got[1] != (Range{5 * MiB, 7 * MiB}) {
		t.Errorf("normalize %v", got)
	}
	if got := normalize(nil, 10*Unit); len(got) != 1 || got[0] != (Range{0, 10 * Unit}) {
		t.Errorf("whole disk %v", got)
	}
	// A disk whose size is not a multiple of a unit: the last piece is shorter.
	size := int64(MiB + 3*bs)
	d := newSick(size)
	d.bad[MiB+bs] = true
	res, _, err := run(t, d, Config{Size: size, BlockSize: bs, Ranges: []Range{{MiB, size}}})
	if err != nil || res.Total != 3*bs || res.Count(Repaired) != 1 || res.Spots[0].Unread != 1 {
		t.Errorf("%v %+v", err, res)
	}
	if d.reads > 10 {
		t.Errorf("%d reads for one range", d.reads)
	}
}

func TestTooManyStops(t *testing.T) {
	d := newSick(MiB)
	for s := int64(0); s < 4*Unit; s += Unit {
		d.bad[s] = true
	}
	res, _, err := run(t, d, Config{Size: MiB, BlockSize: bs, MaxBad: 3})
	if !errors.Is(err, ErrTooMany) || !strings.Contains(err.Error(), "rescue copy") || res.Count(Repaired) != 3 {
		t.Errorf("%v %+v", err, res.Spots)
	}
}

func TestInterrupt(t *testing.T) {
	d := newSick(4 * MiB)
	ctx, cancel := context.WithCancel(context.Background())
	res, err := Run(ctx, d, Config{Size: 4 * MiB, BlockSize: bs}, clock(), func(e Event) {
		if e.Done == MiB {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || !res.Interrupted || res.Checked != MiB {
		t.Errorf("%v %+v", err, res)
	}
	// Canceled while narrowing a failed read down.
	d = newSick(MiB)
	d.bad[0] = true
	ctx, cancel = context.WithCancel(context.Background())
	calls := 0
	cancelOnSecondRead := &cancelDisk{sickDisk: d, after: 1, cancel: cancel, calls: &calls}
	res, err = Run(ctx, cancelOnSecondRead, Config{Size: MiB, BlockSize: bs}, clock(), nil)
	if !errors.Is(err, context.Canceled) || len(d.writes) != 0 || !res.Interrupted {
		t.Errorf("%v writes %v", err, d.writes)
	}
}

type cancelDisk struct {
	*sickDisk
	after  int
	calls  *int
	cancel func()
}

func (c *cancelDisk) ReadAt(p []byte, off int64) (int, error) {
	*c.calls++
	if *c.calls == c.after {
		c.cancel()
	}
	return c.sickDisk.ReadAt(p, off)
}

func TestValidate(t *testing.T) {
	for _, c := range []Config{
		{Size: MiB, BlockSize: 0},
		{Size: MiB, BlockSize: 3000},
		{Size: MiB, BlockSize: 8192},
		{Size: MiB + 1, BlockSize: bs},
		{Size: 0, BlockSize: bs},
		{Size: MiB, BlockSize: bs, Retries: -1},
		{Size: MiB, BlockSize: bs, MaxBad: -1},
		{Size: MiB, BlockSize: bs, Ranges: []Range{{0, 2 * MiB}}},
		{Size: MiB, BlockSize: bs, Ranges: []Range{{-1, 10}}},
		{Size: MiB, BlockSize: bs, Ranges: []Range{{10, 10}}},
	} {
		if _, err := Run(context.Background(), newSick(MiB), c, clock(), nil); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
	if err := (&Config{Size: MiB, BlockSize: 4096}).Validate(); err != nil {
		t.Error(err)
	}
}
