// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package wipe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"testing"
	"time"
)

const MiB = 1 << 20

// memDisk holds data; ignore is a range where writes are silently dropped,
// refuse one where they fail, unreadable one where reads fail.
type memDisk struct {
	data                   []byte
	ignore, refuse, unread [2]int64
}

func newDisk(size int64) *memDisk {
	d := &memDisk{data: make([]byte, size)}
	for i := range d.data {
		d.data[i] = byte(i%251) | 1
	}
	return d
}

func in(r [2]int64, off, n int64) bool { return r[1] > 0 && off < r[1] && r[0] < off+n }

func (d *memDisk) WriteAt(p []byte, off int64) (int, error) {
	if in(d.refuse, off, int64(len(p))) {
		return 0, errors.New("write error")
	}
	for i := range p {
		if pos := off + int64(i); pos < d.ignore[0] || pos >= d.ignore[1] {
			d.data[pos] = p[i]
		}
	}
	return len(p), nil
}

func (d *memDisk) ReadAt(p []byte, off int64) (int, error) {
	if in(d.unread, off, int64(len(p))) {
		return 0, errors.New("input/output error")
	}
	return copy(p, d.data[off:]), nil
}

func clock() func() time.Time {
	t := time.Date(2026, 11, 12, 18, 0, 0, 0, time.UTC)
	return func() time.Time { t = t.Add(10 * time.Millisecond); return t }
}

func run(t *testing.T, d Disk, cfg Config) (*Result, []Event) {
	t.Helper()
	var events []Event
	res, err := Run(context.Background(), d, cfg, clock(), func(e Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	return res, events
}

func TestWipeAndSampledCheck(t *testing.T) {
	d := newDisk(64 * MiB)
	res, events := run(t, d, Config{Size: 64 * MiB, Seed: 7})
	if !bytes.Equal(d.data, make([]byte, 64*MiB)) {
		t.Fatal("not all zeros")
	}
	if !res.Clean() || res.Written != 64*MiB || res.Full || res.Seed != 7 || res.Spots < 1000 || res.Spots > 1032 {
		t.Fatalf("%+v", res)
	}
	sum := sha256.Sum256(make([]byte, res.Checked))
	if res.Checked != int64(res.Spots)*SampleLen || res.Digest != hex.EncodeToString(sum[:]) {
		t.Errorf("checked %d, digest %s", res.Checked, res.Digest)
	}
	if bytes.Count(res.Map, []byte("+")) == 0 || bytes.Contains(res.Map, []byte("?")) || bytes.Contains(res.Map, []byte("-")) {
		t.Errorf("map %s", res.Map)
	}
	if events[0].Phase != PhaseWrite || events[0].ETA <= 0 || events[len(events)-1].Phase != PhaseVerify ||
		events[len(events)-1].Done != res.Checked {
		t.Errorf("events %+v … %+v", events[0], events[len(events)-1])
	}
}

func TestFullCheck(t *testing.T) {
	d := newDisk(10*MiB + 512)
	res, _ := run(t, d, Config{Size: 10*MiB + 512, Full: true})
	if !res.Clean() || res.Checked != 10*MiB+512 || res.Spots != 3 || !res.Full {
		t.Errorf("%+v", res)
	}
}

func TestProblemsShow(t *testing.T) {
	d := newDisk(16 * MiB)
	d.ignore = [2]int64{0, 4096} // the start keeps its data
	res, events := run(t, d, Config{Size: 16 * MiB})
	if res.Clean() || res.NotZero == 0 || res.Map[0] != '-' || events[len(events)-1].Problems == 0 {
		t.Errorf("ignored writes: %+v", res)
	}

	d = newDisk(16 * MiB)
	d.refuse = [2]int64{8 * MiB, 8*MiB + 1}
	res, _ = run(t, d, Config{Size: 16 * MiB, Full: true})
	if res.Clean() || res.WriteFailures != 1 || res.Written != 12*MiB || res.NotZero != 1 {
		t.Errorf("refused write: %+v", res)
	}

	d = newDisk(16 * MiB)
	d.unread = [2]int64{15 * MiB, 16 * MiB}
	res, _ = run(t, d, Config{Size: 16 * MiB})
	if res.Clean() || res.Unreadable == 0 || res.NotZero != 0 {
		t.Errorf("unreadable: %+v", res)
	}
}

func TestStopping(t *testing.T) {
	for _, at := range []Phase{PhaseWrite, PhaseVerify} {
		ctx, cancel := context.WithCancel(context.Background())
		res, err := Run(ctx, newDisk(16*MiB), Config{Size: 16 * MiB}, clock(), func(e Event) {
			if e.Phase == at {
				cancel()
			}
		})
		if !errors.Is(err, context.Canceled) || !res.Interrupted || res.Clean() {
			t.Errorf("%v: %v %+v", at, err, res)
		}
	}
}

func TestSpotsAndConfig(t *testing.T) {
	a, b := spots(64*MiB, 100, 1), spots(64*MiB, 100, 1)
	if !slices.Equal(a, b) || !slices.IsSorted(a) || a[0] != 0 || a[len(a)-1] != 64*MiB-SampleLen {
		t.Errorf("spots %v", a[:3])
	}
	for _, off := range a {
		if off%4096 != 0 || off+SampleLen > 64*MiB {
			t.Fatalf("spot %d", off)
		}
	}
	if c := spots(64*MiB, 100, 2); slices.Equal(a, c) {
		t.Error("another seed, other spots")
	}
	if s := spots(SampleLen, 10, 1); len(s) != 1 || s[0] != 0 {
		t.Errorf("tiny disk %v", s)
	}
	for _, size := range []int64{0, -512, 1000} {
		if _, err := Run(context.Background(), newDisk(MiB), Config{Size: size}, clock(), nil); err == nil {
			t.Errorf("size %d accepted", size)
		}
	}
	res, err := Run(context.Background(), newDisk(3*MiB), Config{Size: 3 * MiB}, clock(), nil)
	if err != nil || !res.Clean() || res.Seed == 0 {
		t.Errorf("%v %+v", err, res)
	}
	if PhaseWrite.String() != "write" || PhaseVerify.String() != "verify" || !allZero(make([]byte, 13)) || allZero([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 1}) {
		t.Error("helpers")
	}
}
