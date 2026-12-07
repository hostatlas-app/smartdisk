// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package readtest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/health"
)

// simDisk is a simulated disk on a simulated clock: every read advances the
// clock by length / speed(offset) plus any extra delay for that offset.
type simDisk struct {
	size   int64
	clock  time.Time
	speed  func(off int64) float64 // bytes per second
	delay  func(off int64) time.Duration
	fail   func(off int64) error
	short  func(off int64) bool // return fewer bytes without an error
	reads  []int64
	cancel func(reads int) bool
	stop   context.CancelFunc
}

func newSim(size int64) *simDisk {
	return &simDisk{size: size, clock: time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC),
		speed: func(int64) float64 { return 200e6 }}
}

func (s *simDisk) now() time.Time { return s.clock }

func (s *simDisk) ReadAt(p []byte, off int64) (int, error) {
	s.reads = append(s.reads, off)
	if s.cancel != nil && s.cancel(len(s.reads)) {
		s.stop()
	}
	if off+int64(len(p)) > s.size {
		return 0, errors.New("read beyond the end")
	}
	s.clock = s.clock.Add(time.Duration(float64(len(p)) / s.speed(off) * float64(time.Second)))
	if s.delay != nil {
		s.clock = s.clock.Add(s.delay(off))
	}
	if s.fail != nil {
		if err := s.fail(off); err != nil {
			return 0, err
		}
	}
	if s.short != nil && s.short(off) {
		return len(p) / 2, nil
	}
	if off+int64(len(p)) == s.size {
		return len(p), io.EOF // allowed: full read at the end
	}
	return len(p), nil
}

const (
	MiB = int64(1) << 20
	GiB = int64(1) << 30
)

func smallCfg(size int64) Config {
	return Config{Size: size, BlockSize: 512, Samples: 10, ChunkMiB: 8, SeqGiB: 0, Slow: 500 * time.Millisecond, ReadLen: int(4 * MiB)}
}

func run(t *testing.T, s *simDisk, cfg Config) *Result {
	t.Helper()
	res, err := Run(context.Background(), s, cfg, s.now, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSamplesLayout(t *testing.T) {
	size := 10*GiB + 1000 // not block-aligned: the tail is ignored
	s := newSim(size)
	cfg := smallCfg(size)
	cfg.SeqGiB = 1
	var events []Event
	res, err := Run(context.Background(), s, cfg, s.now, func(e Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	aligned := size - size%512
	if len(res.Sections) != 2 || res.Sections[0].Label != "Sequential, start" || res.Sections[1].Bytes != GiB {
		t.Fatalf("sections %+v", res.Sections)
	}
	// Sequential end covers exactly the last GiB of the aligned size.
	if want := aligned - GiB; !contains(s.reads, want) {
		t.Errorf("end section does not start at %d", want)
	}
	if len(res.Rates) != 10 || res.RateOffsets[0] != 0 || res.RateOffsets[9] != alignDown(aligned-8*MiB, 512) {
		t.Errorf("sample offsets %v", res.RateOffsets)
	}
	for _, off := range res.RateOffsets {
		if off%512 != 0 {
			t.Errorf("unaligned sample at %d", off)
		}
	}
	if want := 2*GiB + 10*8*MiB; res.BytesRead != want {
		t.Errorf("read %d, want %d", res.BytesRead, want)
	}
	for _, off := range s.reads {
		if off%512 != 0 {
			t.Errorf("unaligned read at %d", off)
		}
	}
	if res.Level != health.Good || res.Verdict != "no read errors, consistent speed" || len(res.Dips) != 0 || res.Dips == nil {
		t.Errorf("level %v %q dips %v", res.Level, res.Verdict, res.Dips)
	}
	if r := res.AvgRate(); r < 199e6 || r > 201e6 {
		t.Errorf("avg rate %f", r)
	}
	if res.Elapsed != res.Busy {
		t.Errorf("elapsed %v busy %v", res.Elapsed, res.Busy)
	}
	// Progress: sequential events, then one per sample.
	last := events[len(events)-1]
	if last.Phase != PhaseSamples || last.Sample != 10 || last.Samples != 10 || last.Position < 99 || last.Rate != res.Rates[9] {
		t.Errorf("last event %+v", last)
	}
	if events[0].Phase != PhaseSequential || events[0].Label != "Sequential, start" || events[0].Total != GiB {
		t.Errorf("first event %+v", events[0])
	}
}

func contains(xs []int64, v int64) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func TestSeqLimitedToHalfTheDisk(t *testing.T) {
	size := 100 * MiB
	s := newSim(size)
	cfg := smallCfg(size)
	cfg.SeqGiB = 4
	cfg.ChunkMiB = 1000 // larger than the disk: one chunk = whole disk
	cfg.Samples = 2
	res := run(t, s, cfg)
	if res.Sections[0].Bytes != 50*MiB || res.Sections[1].Bytes != 50*MiB {
		t.Errorf("sections %+v", res.Sections)
	}
	if res.RateOffsets[0] != 0 || res.RateOffsets[1] != 0 {
		t.Errorf("offsets %v", res.RateOffsets)
	}
}

func TestReadErrorsAreBad(t *testing.T) {
	size := 4 * GiB
	s := newSim(size)
	bad := errors.New("input/output error")
	s.fail = func(off int64) error {
		if off == 0 {
			return bad
		}
		return nil
	}
	res := run(t, s, smallCfg(size))
	if len(res.Errors) != 1 || res.Errors[0].Offset != 0 || res.Errors[0].Length != ReadLen || !errors.Is(res.Errors[0].Err, bad) {
		t.Fatalf("errors %+v", res.Errors)
	}
	if res.Level != health.Bad || !strings.Contains(res.Verdict, "read errors") {
		t.Errorf("level %v %q", res.Level, res.Verdict)
	}
	if res.Interrupted {
		t.Error("an error must not stop the test")
	}
}

func TestShortReadIsAnError(t *testing.T) {
	size := 1 * GiB
	s := newSim(size)
	s.short = func(off int64) bool { return off == 0 }
	res := run(t, s, smallCfg(size))
	if len(res.Errors) != 1 || !errors.Is(res.Errors[0].Err, io.ErrUnexpectedEOF) {
		t.Errorf("errors %+v", res.Errors)
	}
}

func TestEOFOnFullReadIsFine(t *testing.T) {
	size := 64 * MiB
	s := newSim(size)
	cfg := smallCfg(size)
	cfg.Full = true
	res := run(t, s, cfg)
	if len(res.Errors) != 0 {
		t.Errorf("errors %+v", res.Errors)
	}
}

func TestSlowReadIsCaution(t *testing.T) {
	size := 4 * GiB
	s := newSim(size)
	s.delay = func(off int64) time.Duration {
		if off == 0 {
			return 900 * time.Millisecond
		}
		return 0
	}
	res := run(t, s, smallCfg(size))
	if len(res.Slow) != 1 || res.Slow[0] != 0 || res.Longest < 900*time.Millisecond {
		t.Errorf("slow %v longest %v", res.Slow, res.Longest)
	}
	if res.Level != health.Caution {
		t.Errorf("level %v", res.Level)
	}
}

func TestSpeedDips(t *testing.T) {
	size := 10 * GiB
	// HDD: gradual slowdown from 250 to 120 MB/s, one weak area around the
	// 5th of 10 samples (at 4/9 of the disk).
	weak := (size - 8*MiB) * 4 / 9
	speed := func(off int64) float64 {
		v := 250e6 - 130e6*float64(off)/float64(size)
		if off >= weak-200*MiB && off < weak+200*MiB {
			v /= 4
		}
		return v
	}
	t.Run("hdd", func(t *testing.T) {
		s := newSim(size)
		s.speed = speed
		res := run(t, s, smallCfg(size))
		if len(res.Dips) != 1 {
			t.Fatalf("dips %+v rates %v", res.Dips, res.Rates)
		}
		d := res.Dips[0]
		if d.Offset < weak-200*MiB || d.Offset >= weak+200*MiB || d.Rate >= DipFactor*d.Expected {
			t.Errorf("dip %+v", d)
		}
		if res.Level != health.Caution {
			t.Errorf("level %v", res.Level)
		}
	})
	t.Run("gradual slowdown is not a dip", func(t *testing.T) {
		s := newSim(size)
		s.speed = func(off int64) float64 { return 250e6 - 130e6*float64(off)/float64(size) }
		if res := run(t, s, smallCfg(size)); len(res.Dips) != 0 || res.Level != health.Good {
			t.Errorf("dips %+v", res.Dips)
		}
	})
	t.Run("ssd ignores dips", func(t *testing.T) {
		s := newSim(size)
		s.speed = speed
		cfg := smallCfg(size)
		cfg.SolidState = true
		res := run(t, s, cfg)
		if res.Dips != nil || res.Level != health.Good || res.Verdict != "no read errors, no slow reads" {
			t.Errorf("dips %v level %v %q", res.Dips, res.Level, res.Verdict)
		}
		if res.Summary().SpeedDips != nil {
			t.Error("SSD summary has speed dips")
		}
	})
}

func TestFullScan(t *testing.T) {
	size := 1000 * MiB
	s := newSim(size)
	s.speed = func(off int64) float64 { return 100e6 + float64(off)/10 }
	cfg := smallCfg(size)
	cfg.Full = true
	var events []Event
	res, err := Run(context.Background(), s, cfg, s.now, func(e Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	if res.BytesRead != size {
		t.Errorf("read %d", res.BytesRead)
	}
	// One rate per ~1 % of the disk (4 MiB reads, 10 MiB buckets → every 12 MiB).
	if len(res.Rates) < 50 || len(res.Rates) > 101 || res.RateOffsets[0] != 0 {
		t.Errorf("%d rates, offsets %v", len(res.Rates), res.RateOffsets[:3])
	}
	last := events[len(events)-1]
	if last.Phase != PhaseFull || last.Done != size || last.ETA != 0 {
		t.Errorf("last event %+v", last)
	}
	mid := events[len(events)/2]
	if mid.ETA <= 0 || mid.Rate <= 0 {
		t.Errorf("mid event %+v", mid)
	}
	rt := res.Summary()
	if rt.Mode != "full" || rt.Samples != 0 || rt.MinMBps >= rt.MaxMBps {
		t.Errorf("summary %+v", rt)
	}
}

func TestTinyFullScan(t *testing.T) {
	s := newSim(4096)
	cfg := smallCfg(4096)
	cfg.Full = true
	res := run(t, s, cfg)
	if res.BytesRead != 4096 || len(res.Rates) != 1 {
		t.Errorf("read %d rates %v", res.BytesRead, res.Rates)
	}
}

func TestInterrupt(t *testing.T) {
	for _, full := range []bool{false, true} {
		size := 2 * GiB
		s := newSim(size)
		ctx, cancel := context.WithCancel(context.Background())
		s.stop = cancel
		s.cancel = func(n int) bool { return n == 3 }
		cfg := smallCfg(size)
		cfg.Full = full
		cfg.SeqGiB = 1
		res, err := Run(ctx, s, cfg, s.now, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Interrupted || len(s.reads) != 3 || res.BytesRead != 3*4*MiB {
			t.Errorf("full=%v interrupted %v reads %d bytes %d", full, res.Interrupted, len(s.reads), res.BytesRead)
		}
		if res.Summary() != nil {
			t.Error("interrupted test has a summary")
		}
		cancel()
	}
	// Interrupted during the samples phase.
	size := 1 * GiB
	s := newSim(size)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.stop = cancel
	s.cancel = func(n int) bool { return n == 5 }
	res, _ := Run(ctx, s, smallCfg(size), s.now, nil)
	if !res.Interrupted || len(res.Rates) != 2 {
		t.Errorf("interrupted %v rates %d", res.Interrupted, len(res.Rates))
	}
}

func TestSummary(t *testing.T) {
	size := 4 * GiB
	s := newSim(size)
	cfg := smallCfg(size)
	cfg.SeqGiB = 1
	res := run(t, s, cfg)
	rt := res.Summary()
	b, _ := json.Marshal(rt)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	want := map[string]any{
		"mode": "samples", "bytes_read": float64(2*GiB + 80*MiB), "disk_bytes": float64(size),
		"samples": float64(10), "sample_mib": float64(8), "read_errors": float64(0), "slow_reads": float64(0),
		"slow_threshold_ms": float64(500), "speed_dips": float64(0), "avg_mb_s": 200.0, "min_mb_s": 200.0,
		"max_mb_s": 200.0, "longest_read_ms": float64(20), "duration_s": float64(11), "result": "GOOD",
		"verdict": "no read errors, consistent speed",
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %v, want %v", k, m[k], v)
		}
	}
	if len(m) != len(want) {
		t.Errorf("fields %v", m)
	}
}

func TestSampleStatsEmpty(t *testing.T) {
	var r Result
	if a, b, c := r.SampleStats(); a != 0 || b != 0 || c != 0 {
		t.Error("non-zero stats")
	}
	if r.AvgRate() != 0 {
		t.Error("rate without time")
	}
}

func TestValidate(t *testing.T) {
	ok := smallCfg(GiB)
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []func(c *Config){
		func(c *Config) { c.BlockSize = 0 },
		func(c *Config) { c.BlockSize = 520 },
		func(c *Config) { c.Size = 100 },
		func(c *Config) { c.Samples = 1 },
		func(c *Config) { c.ChunkMiB = 0 },
		func(c *Config) { c.SeqGiB = -1 },
		func(c *Config) { c.Slow = 0 },
		func(c *Config) { c.ReadLen = 1000 },
		func(c *Config) { c.ReadLen = -512 },
	}
	for i, mutate := range bad {
		c := ok
		mutate(&c)
		if c.Validate() == nil {
			t.Errorf("case %d accepted: %+v", i, c)
		}
		if _, err := Run(context.Background(), newSim(GiB), c, nil, nil); err == nil {
			t.Errorf("case %d: Run accepted", i)
		}
	}
	// Full scans do not need sample parameters.
	full := Config{Size: GiB, BlockSize: 4096, Full: true, Slow: time.Second}
	if err := full.Validate(); err != nil {
		t.Error(err)
	}
}

func TestDefaultsAndRealClock(t *testing.T) {
	cfg := Defaults
	cfg.Size, cfg.BlockSize = 16*MiB, 512
	cfg.Samples, cfg.ChunkMiB = 2, 1
	res, err := Run(context.Background(), strings.NewReader(strings.Repeat("x", int(16*MiB))), cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Config.ReadLen != ReadLen || len(res.Errors) != 0 {
		t.Errorf("readlen %d errors %v", res.Config.ReadLen, res.Errors)
	}
}
