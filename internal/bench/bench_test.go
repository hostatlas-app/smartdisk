// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package bench

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// clock advances only when the simulated disk works.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

// simDisk takes perByte for every byte and seek per request, and can fail.
type simDisk struct {
	c        *clock
	buf      []byte
	seek     time.Duration
	perMiB   time.Duration
	failAt   int // fail the n-th request (1-based), 0 = never
	requests int
	offsets  []int64
}

func (d *simDisk) cost(n int) {
	d.c.t = d.c.t.Add(d.seek + time.Duration(int64(d.perMiB)*int64(n)/(1<<20)))
}

func (d *simDisk) ReadAt(p []byte, off int64) (int, error) {
	d.requests++
	d.offsets = append(d.offsets, off)
	if d.requests == d.failAt {
		return 0, errors.New("input/output error")
	}
	d.cost(len(p))
	return copy(p, d.buf[off:]), nil
}

func (d *simDisk) WriteAt(p []byte, off int64) (int, error) {
	d.requests++
	d.offsets = append(d.offsets, off)
	if d.requests == d.failAt {
		return 0, errors.New("disk full")
	}
	d.cost(len(p))
	return copy(d.buf[off:], p), nil
}

func setup(size int) (*clock, *simDisk, *simDisk) {
	c := &clock{t: time.Unix(0, 0)}
	return c, &simDisk{c: c, buf: make([]byte, size), seek: 100 * time.Microsecond, perMiB: 2 * time.Millisecond},
		&simDisk{c: c, buf: make([]byte, 4<<20), seek: 50 * time.Microsecond, perMiB: 4 * time.Millisecond}
}

func cfg() Config {
	return Config{Size: 8 << 20, BlockSize: 512, Duration: time.Second, FileSize: 4 << 20}
}

func TestRunAllFour(t *testing.T) {
	c, dev, file := setup(8 << 20)
	var events []Event
	r, err := Run(context.Background(), dev, file, cfg(), c.now, rand.New(rand.NewPCG(1, 2)), func(e Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tests) != 4 || r.Interrupted {
		t.Fatalf("%+v", r)
	}
	seq, _ := r.Get(SeqRead)
	// 1 MiB costs 2.1 ms: about 476 MB/s and a second of reading.
	if bps := seq.BytesPerSecond(); bps < 4.9e8 || bps > 5.0e8 || seq.Elapsed < time.Second || seq.Err != nil {
		t.Errorf("seq read %.0f B/s, %v", bps, seq.Elapsed)
	}
	rr, _ := r.Get(RandRead)
	if iops := rr.IOPS(); iops < 9200 || iops > 9350 || rr.AvgLatency() != rr.Elapsed/time.Duration(rr.Ops) {
		t.Errorf("rand read %.0f IOPS", iops)
	}
	if rr.MaxLatency < 100*time.Microsecond {
		t.Errorf("max latency %v", rr.MaxLatency)
	}
	sw, _ := r.Get(SeqWrite)
	if bps := sw.BytesPerSecond(); bps < 2.5e8 || bps > 2.7e8 {
		t.Errorf("seq write %.0f B/s", bps)
	}
	// The write data is random, the sequential write wrapped around the file.
	if bytes.Count(file.buf, []byte{0}) > len(file.buf)/100 {
		t.Error("write data is not random")
	}
	// Random reads and writes are aligned and inside the disk / the written part.
	for _, o := range dev.offsets {
		if o%512 != 0 || o >= 8<<20 {
			t.Fatalf("read at %d", o)
		}
	}
	for _, o := range file.offsets {
		if o%RandBlock != 0 || o >= 4<<20 {
			t.Fatalf("write at %d", o)
		}
	}
	if _, ok := r.Get(Test("other")); ok {
		t.Error("unknown test found")
	}
	last := events[len(events)-1]
	if last.Test != RandWrite || last.Index != 3 || last.Count != 4 || last.Fraction != 1 || last.BytesPerSecond <= 0 {
		t.Errorf("last event %+v", last)
	}
}

func TestReadOnlyAndLargeSectors(t *testing.T) {
	c, dev, _ := setup(8 << 20)
	conf := cfg()
	conf.BlockSize = 8192
	r, err := Run(context.Background(), dev, nil, conf, c.now, rand.New(rand.NewPCG(1, 2)), nil)
	if err != nil || len(r.Tests) != 2 {
		t.Fatalf("%v %+v", err, r)
	}
	for _, o := range dev.offsets {
		if o%8192 != 0 {
			t.Fatalf("read at %d", o)
		}
	}
	// A scratch file without a size: no write tests either.
	conf.FileSize = 0
	_, _, file := setup(8 << 20)
	if r, _ := Run(context.Background(), dev, file, conf, c.now, rand.New(rand.NewPCG(1, 2)), nil); len(r.Tests) != 2 {
		t.Errorf("%d tests", len(r.Tests))
	}
}

func TestErrors(t *testing.T) {
	c, dev, file := setup(8 << 20)
	dev.failAt = 3
	r, _ := Run(context.Background(), dev, file, cfg(), c.now, rand.New(rand.NewPCG(1, 2)), nil)
	seq, _ := r.Get(SeqRead)
	if seq.Err == nil || seq.Ops != 2 || len(r.Tests) != 4 {
		t.Errorf("%+v", seq)
	}

	// The first write fails: nothing to write randomly into.
	c, dev, file = setup(8 << 20)
	file.failAt = 1
	r, _ = Run(context.Background(), dev, file, cfg(), c.now, rand.New(rand.NewPCG(1, 2)), nil)
	rw, _ := r.Get(RandWrite)
	if sw, _ := r.Get(SeqWrite); sw.Err == nil || rw.Err == nil || !strings.Contains(rw.Err.Error(), "wrote nothing") {
		t.Errorf("%+v %+v", sw, rw)
	}

	for _, bad := range []Config{
		{Size: 8 << 20, BlockSize: 0, Duration: time.Second},
		{Size: 8 << 20, BlockSize: 3000, Duration: time.Second},
		{Size: 8 << 20, BlockSize: 2 << 20, Duration: time.Second},
		{Size: 1000, BlockSize: 512, Duration: time.Second},
		{Size: 8 << 20, BlockSize: 512},
		{Size: 8 << 20, BlockSize: 512, Duration: time.Second, FileSize: 4096},
	} {
		if _, err := Run(context.Background(), dev, file, bad, c.now, rand.New(rand.NewPCG(1, 2)), nil); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestInterrupted(t *testing.T) {
	c, dev, file := setup(8 << 20)
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	r, _ := Run(ctx, dev, file, cfg(), c.now, rand.New(rand.NewPCG(1, 2)), func(Event) {
		if n++; n == 5 {
			cancel()
		}
	})
	if !r.Interrupted || len(r.Tests) != 1 || r.Tests[0].Ops != 5 {
		t.Errorf("%+v", r)
	}
}

func TestZeroTime(t *testing.T) {
	var m Measure
	if m.BytesPerSecond() != 0 || m.IOPS() != 0 || m.AvgLatency() != 0 {
		t.Error("values without time")
	}
}

func TestTitles(t *testing.T) {
	for test, want := range map[Test]string{SeqRead: "Sequential read", RandRead: "Random read 4K", SeqWrite: "Sequential write", RandWrite: "Random write 4K"} {
		if test.Title() != want {
			t.Errorf("%s: %s", test, test.Title())
		}
	}
}

func TestBottleneck(t *testing.T) {
	cases := []struct {
		speed int
		read  float64
		want  string
	}{
		{2, 40e6, "limited by the USB 2.0 connection"},
		{2, 20e6, ""},
		{1, 1e6, "limited by the USB 1.1 connection"},
		{3, 430e6, "about as fast as the USB 5 Gbit/s connection allows"},
		{3, 200e6, ""},
		{4, 1000e6, "USB 10 Gbit/s"},
		{5, 1900e6, "USB 20 Gbit/s"},
		{-1, 5e9, ""},
	}
	for _, c := range cases {
		got := Bottleneck(c.speed, c.read)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%d %.0f: %q", c.speed, c.read, got)
		}
	}
}
