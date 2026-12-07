// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package capacity

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/health"
)

const MiB = 1 << 20

// stick stores real bytes; what lies beyond is wrapped onto the start
// (wrap) or dropped and read as zeros – or fails (failBeyond).
type stick struct {
	data       []byte
	wrap       bool
	failBeyond bool
	badSector  int64 // unreadable, -1 for none
	reads      int
}

func newStick(real int64) *stick { return &stick{data: make([]byte, real), badSector: -1} }

func (s *stick) real() int64 { return int64(len(s.data)) }

func (s *stick) WriteAt(p []byte, off int64) (int, error) {
	for i := range p {
		pos := off + int64(i)
		switch {
		case pos < s.real():
			s.data[pos] = p[i]
		case s.wrap:
			s.data[pos%s.real()] = p[i]
		case s.failBeyond:
			return i, errors.New("write error")
		}
	}
	return len(p), nil
}

func (s *stick) ReadAt(p []byte, off int64) (int, error) {
	s.reads++
	if s.badSector >= 0 && off <= s.badSector && s.badSector < off+int64(len(p)) {
		return 0, errors.New("input/output error")
	}
	for i := range p {
		pos := off + int64(i)
		switch {
		case pos < s.real():
			p[i] = s.data[pos]
		case s.wrap:
			p[i] = s.data[pos%s.real()]
		case s.failBeyond:
			return i, errors.New("input/output error")
		default:
			p[i] = 0
		}
	}
	return len(p), nil
}

func clock() func() time.Time {
	t := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	return func() time.Time { t = t.Add(10 * time.Millisecond); return t }
}

func run(t *testing.T, d Disk, size int64) (*Result, []Event) {
	t.Helper()
	var events []Event
	res, err := Run(context.Background(), d, Config{Size: size, Seed: 42}, clock(), func(e Event) {
		e.Cells = bytes.Clone(e.Cells)
		events = append(events, e)
	})
	if err != nil {
		t.Fatal(err)
	}
	return res, events
}

func text(n int64) string { return fmt.Sprintf("%d MiB", n/MiB) }

func TestAGenuineStick(t *testing.T) {
	s := newStick(8 * MiB)
	res, events := run(t, s, 8*MiB)
	if res.Good != 8*MiB || res.Overwritten+res.Lost != 0 || res.FirstBad != -1 || res.Wrap != 0 || res.Written != 8*MiB {
		t.Fatalf("%+v", res)
	}
	if string(res.Map) != strings.Repeat("+", MapCells) || res.Usable() != 8*MiB {
		t.Errorf("map %s", res.Map)
	}
	level, verdict := res.Verdict(text)
	if level != health.Good || verdict != "genuine – all 8 MiB were written and read back correctly" {
		t.Errorf("%v %q", level, verdict)
	}
	// Two writes and two reads of 4 MiB; the map shows what was written first.
	if len(events) != 4 || events[0].Phase != PhaseWrite || events[3].Phase != PhaseVerify || events[3].Done != 8*MiB {
		t.Fatalf("events %+v", events)
	}
	if !strings.HasPrefix(string(events[0].Cells), strings.Repeat("~", MapCells/2)+"?") || events[0].ETA <= 0 || events[2].Rate <= 0 {
		t.Errorf("first event %s, eta %v", events[0].Cells, events[0].ETA)
	}
}

func TestAStickThatWrapsAround(t *testing.T) {
	s := newStick(3 * MiB)
	s.wrap = true
	res, _ := run(t, s, 8*MiB)
	// The last writes to each real sector win: 3 MiB read back as written.
	if res.Good != 3*MiB || res.Overwritten != 5*MiB || res.Lost != 0 || res.Wrap != 3*MiB || res.FirstBad != 0 {
		t.Fatalf("%+v", res)
	}
	level, verdict := res.Verdict(text)
	if level != health.Bad || !strings.HasPrefix(verdict, "counterfeit – only 3 MiB of 8 MiB really exist") {
		t.Errorf("%v %q", level, verdict)
	}
	if res.Usable() != 3*MiB {
		t.Errorf("usable %d", res.Usable())
	}
	if res.Map[0] != '-' || res.Map[MapCells-1] != '+' {
		t.Errorf("map %s", res.Map)
	}
}

func TestAStickThatDropsWrites(t *testing.T) {
	s := newStick(5 * MiB)
	res, _ := run(t, s, 8*MiB)
	if res.Good != 5*MiB || res.Lost != 3*MiB || res.Overwritten != 0 || res.FirstBad != 5*MiB || res.WriteFails != 0 {
		t.Fatalf("%+v", res)
	}
	if res.Usable() != 5*MiB {
		t.Errorf("usable %d", res.Usable())
	}
	if _, v := res.Verdict(text); v != "only 5 MiB of 8 MiB could be stored and read back – 3 MiB are lost" {
		t.Errorf("%q", v)
	}
	// A device that refuses writes and reads beyond its size: the same, and
	// the unreadable chunk is checked sector by sector.
	s = newStick(5*MiB + 512)
	s.failBeyond = true
	res, _ = run(t, s, 8*MiB)
	if res.Good != 5*MiB+512 || res.Lost != 3*MiB-512 || res.WriteFails != 1 || res.Usable() != 5*MiB {
		t.Fatalf("refusing: %+v", res)
	}
}

func TestOneUnreadableSector(t *testing.T) {
	s := newStick(8 * MiB)
	s.badSector = 6*MiB + 1024
	res, _ := run(t, s, 8*MiB)
	if res.Good != 8*MiB-512 || res.Lost != 512 || res.FirstBad != 6*MiB+1024 {
		t.Fatalf("%+v", res)
	}
	if c := res.Map[(6*MiB+1024)*MapCells/(8*MiB)]; c != '-' {
		t.Errorf("cell %c", c)
	}
}

func TestStopping(t *testing.T) {
	for _, stopAt := range []Phase{PhaseWrite, PhaseVerify} {
		ctx, cancel := context.WithCancel(context.Background())
		s := newStick(8 * MiB)
		res, err := Run(ctx, s, Config{Size: 8 * MiB}, clock(), func(e Event) {
			if e.Phase == stopAt {
				cancel()
			}
		})
		if !errors.Is(err, context.Canceled) || !res.Interrupted {
			t.Fatalf("%v: %v %+v", stopAt, err, res)
		}
		level, verdict := res.Verdict(text)
		if level != health.Unknown || !strings.HasPrefix(verdict, "stopped") {
			t.Errorf("%v: %v %q", stopAt, level, verdict)
		}
		if stopAt == PhaseVerify && (res.Good != 4*MiB || res.Unchecked != 4*MiB || res.Usable() != 0) {
			t.Errorf("verify: %+v", res)
		}
	}
	// Stopped after a problem: the verdict says so.
	ctx, cancel := context.WithCancel(context.Background())
	s := newStick(3 * MiB)
	res, _ := Run(ctx, s, Config{Size: 8 * MiB}, clock(), func(e Event) {
		if e.Phase == PhaseVerify && e.Done == 4*MiB {
			cancel()
		}
	})
	if level, v := res.Verdict(text); level != health.Bad || !strings.Contains(v, "could not be read back correctly") {
		t.Errorf("%v %q", level, v)
	}
}

func TestStampsAndConfig(t *testing.T) {
	a, b := make([]byte, 1024), make([]byte, 1024)
	fill(a, 0, 1)
	fill(b, 0, 2)
	if bytes.Equal(a[24:512], b[24:512]) || bytes.Equal(a[24:512], a[512+24:]) {
		t.Error("data must differ per run and per sector")
	}
	// Another run's stamp is lost, not foreign.
	if st, _ := check(b[:512], a[:512], 0, 1); st != lost {
		t.Errorf("other seed: %v", st)
	}
	if st, other := check(a[512:], a[:512], 0, 1); st != foreign || other != 512 {
		t.Errorf("foreign: %v %d", st, other)
	}
	for _, size := range []int64{0, -512, 1000} {
		if _, err := Run(context.Background(), newStick(MiB), Config{Size: size}, clock(), nil); err == nil {
			t.Errorf("size %d accepted", size)
		}
	}
	// No progress function, a seed of 0, and a size that is not a multiple of a chunk.
	res, err := Run(context.Background(), newStick(MiB+512), Config{Size: MiB + 512}, clock(), nil)
	if err != nil || res.Good != MiB+512 {
		t.Errorf("%v %+v", err, res)
	}
	if PhaseWrite.String() != "write" || PhaseVerify.String() != "verify" {
		t.Error("phase names")
	}
	var _ io.ReaderAt = newStick(1)
}
