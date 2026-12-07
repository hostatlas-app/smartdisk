// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package rescue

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

// disk is a simulated failing disk: every byte is (offset/bs) % 251 + 1,
// so a copied sector is recognizable. bad sectors always fail; flaky ones
// fail the given number of times first.
type disk struct {
	size   int64
	bad    map[int64]bool
	flaky  map[int64]int
	reads  []int64 // offsets of all reads
	onRead func(n int)
}

func newDisk(sectors int64) *disk {
	return &disk{size: sectors * bs, bad: map[int64]bool{}, flaky: map[int64]int{}}
}

func pattern(off int64) byte { return byte((off/bs)%251 + 1) }

var errIO = errors.New("input/output error")

func (d *disk) ReadAt(p []byte, off int64) (int, error) {
	d.reads = append(d.reads, off)
	if d.onRead != nil {
		d.onRead(len(d.reads))
	}
	if off >= d.size {
		return 0, io.EOF
	}
	fail := false
	for s := off - off%bs; s < off+int64(len(p)); s += bs {
		if d.bad[s] {
			fail = true
		}
		if d.flaky[s] > 0 {
			d.flaky[s]--
			fail = true
		}
	}
	if fail {
		return 0, errIO
	}
	n := min(int64(len(p)), d.size-off)
	for i := int64(0); i < n; i++ {
		p[i] = pattern(off + i)
	}
	if n < int64(len(p)) {
		return int(n), io.EOF
	}
	return int(n), nil
}

// image is an in-memory destination. failAt > 0 fails that write and all later ones.
type image struct {
	data   []byte
	fail   error
	writes int
	failAt int
}

func (im *image) WriteAt(p []byte, off int64) (int, error) {
	im.writes++
	if im.fail != nil && im.writes >= im.failAt {
		return 0, im.fail
	}
	copy(im.data[off:], p)
	return len(p), nil
}

// clock advances 1 ms per call.
func clock() func() time.Time {
	t := time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	return func() time.Time { t = t.Add(time.Millisecond); return t }
}

func cfg() Config { return Config{BlockSize: bs, ReadLen: 8 * bs} }

func run(t *testing.T, d *disk, m *Map, c Config) (*Result, *image) {
	t.Helper()
	im := &image{data: make([]byte, d.size)}
	res, err := Run(context.Background(), d, im, m, c, clock(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res, im
}

// checkImage: every rescued sector holds the disk's data, every other one zeros.
func checkImage(t *testing.T, m *Map, im *image) {
	t.Helper()
	for _, a := range m.Areas {
		for off := a.Pos; off < a.End(); off++ {
			want := byte(0)
			if a.Status == Done {
				want = pattern(off)
			}
			if im.data[off] != want {
				t.Fatalf("image byte %d (%c area) = %d, want %d", off, a.Status, im.data[off], want)
			}
		}
	}
}

func TestHealthyDiskIsCopiedCompletely(t *testing.T) {
	d := newDisk(100)
	m := NewMap(d.size)
	saves := 0
	im := &image{data: make([]byte, d.size)}
	res, err := Run(context.Background(), d, im, m, cfg(), clock(), func(*Map) error { saves++; return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Complete() || res.Interrupted || res.Rescued != d.size || res.Bad != 0 || res.Errors != 0 {
		t.Fatalf("result %+v", res)
	}
	if len(m.Areas) != 1 || m.Areas[0] != (Area{0, d.size, Done}) || m.Phase != PhaseFinished {
		t.Fatalf("map %+v", m)
	}
	checkImage(t, m, im)
	if len(d.reads) != 13 { // 100 sectors in blocks of 8
		t.Errorf("%d reads, want 13", len(d.reads))
	}
	if saves != 5 { // after each of the 4 passes and at the end
		t.Errorf("%d saves, want 5", saves)
	}
}

func TestBadSectorsAreIsolatedAndTheRestRescued(t *testing.T) {
	d := newDisk(200)
	for _, s := range []int64{17, 18, 120} {
		d.bad[s*bs] = true
	}
	m := NewMap(d.size)
	res, im := run(t, d, m, cfg())
	if res.Bad != 3*bs || res.Rescued != d.size-3*bs || !res.Complete() {
		t.Fatalf("result %+v", res)
	}
	want := []Area{{17 * bs, 2 * bs, Bad}, {120 * bs, bs, Bad}}
	if len(res.BadAreas) != 2 || res.BadAreas[0] != want[0] || res.BadAreas[1] != want[1] {
		t.Fatalf("bad areas %+v", res.BadAreas)
	}
	checkImage(t, m, im)
}

func TestForwardPassSkipsDamagedAreas(t *testing.T) {
	d := newDisk(1024)
	for s := int64(256); s < 512; s++ { // a damaged quarter
		d.bad[s*bs] = true
	}
	m := NewMap(d.size)
	c := cfg()
	c.MaxSkip = 128 * bs // on a real disk 1 % of it
	var copyReads int
	d.onRead = func(int) {
		if m.Phase == PhaseCopy {
			copyReads++
		}
	}
	res, im := run(t, d, m, c)
	// Without skipping the copy pass would read all 128 blocks; with it the
	// 32 damaged blocks cost only a few failed reads before the rest is reached.
	if copyReads > 128-32+6 {
		t.Errorf("copy pass made %d reads", copyReads)
	}
	if res.Bad != 256*bs || res.Rescued != d.size-256*bs {
		t.Fatalf("result %+v", res)
	}
	checkImage(t, m, im)
}

func TestFlakySectorsAreRescuedOnALaterTry(t *testing.T) {
	d := newDisk(64)
	d.flaky[10*bs] = 1 // fails in the copy pass, reads in the scrape
	d.flaky[40*bs] = 2 // fails in copy and scrape, reads on the first retry
	d.flaky[50*bs] = 5 // stays unreadable with one retry
	m := NewMap(d.size)
	c := cfg()
	c.Retries = 1
	res, im := run(t, d, m, c)
	if res.Bad != bs || len(res.BadAreas) != 1 || res.BadAreas[0].Pos != 50*bs {
		t.Fatalf("result %+v", res)
	}
	checkImage(t, m, im)

	// Run again: a finished rescue with retries tries its bad sectors once more.
	d.flaky[50*bs] = 0
	res, im2 := run(t, d, m, c)
	if res.Bad != 0 || res.Rescued != d.size {
		t.Fatalf("second run %+v", res)
	}
	if im2.data[50*bs] != pattern(50*bs) {
		t.Error("retried sector not written")
	}
}

func TestInterruptedRescueContinues(t *testing.T) {
	d := newDisk(400)
	d.bad[100*bs] = true
	m := NewMap(d.size)
	ctx, cancel := context.WithCancel(context.Background())
	d.onRead = func(n int) {
		if n == 20 {
			cancel()
		}
	}
	im := &image{data: make([]byte, d.size)}
	var saved bytes.Buffer
	res, err := Run(ctx, d, im, m, cfg(), clock(), func(m *Map) error {
		saved.Reset()
		return m.Write(&saved, "test")
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Interrupted || res.Complete() || res.Pending == 0 {
		t.Fatalf("result %+v", res)
	}

	// Continue from the saved mapfile, into the same image.
	m2, err := ReadMap(&saved, d.size)
	if err != nil {
		t.Fatal(err)
	}
	if m2.Total(Done) != res.Rescued || m2.Pos == 0 {
		t.Fatalf("saved map: %d done at %#x", m2.Total(Done), m2.Pos)
	}
	d.onRead = nil
	before := len(d.reads)
	res2, err := Run(context.Background(), d, im, m2, cfg(), clock(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !res2.Complete() || res2.Bad != bs || res2.Rescued != d.size-bs {
		t.Fatalf("continued %+v", res2)
	}
	// Nothing rescued in the first run is read again.
	for _, off := range d.reads[before:] {
		for _, a := range m.Find(Done) {
			if off >= a.Pos && off < a.End() {
				t.Fatalf("re-read %#x, rescued before", off)
			}
		}
	}
	checkImage(t, m2, im)
}

func TestWriteErrorEndsTheRescue(t *testing.T) {
	d := newDisk(64)
	m := NewMap(d.size)
	saves := 0
	full := errors.New("no space left on device")
	res, err := Run(context.Background(), d, &image{data: make([]byte, d.size), fail: full}, m, cfg(), clock(),
		func(*Map) error { saves++; return nil }, nil)
	if !errors.Is(err, full) || !strings.Contains(err.Error(), "writing the image") {
		t.Fatalf("err = %v", err)
	}
	if res == nil || res.Rescued != 0 || saves != 1 {
		t.Fatalf("result %+v, %d saves", res, saves)
	}
}

// A disk that needs every pass: a skipped area, failed blocks, a sector
// that reads on the first retry and one that never does.
func everyPass() *disk {
	d := newDisk(256)
	for s := int64(64); s < 96; s++ {
		d.bad[s*bs] = true
	}
	d.flaky[20*bs] = 3
	d.bad[200*bs] = true
	return d
}

func everyPassConfig() Config {
	c := cfg()
	c.Retries, c.MaxSkip, c.SaveEvery = 2, 64*bs, 3*time.Millisecond
	return c
}

func TestEveryWriteErrorEndsTheRescue(t *testing.T) {
	d := everyPass()
	ok := &image{data: make([]byte, d.size)}
	if _, err := Run(context.Background(), d, ok, NewMap(d.size), everyPassConfig(), clock(), nil, nil); err != nil {
		t.Fatal(err)
	}
	full := errors.New("no space left on device")
	for k := 1; k <= ok.writes; k++ {
		d := everyPass()
		im := &image{data: make([]byte, d.size), fail: full, failAt: k}
		if _, err := Run(context.Background(), d, im, NewMap(d.size), everyPassConfig(), clock(), nil, nil); !errors.Is(err, full) {
			t.Fatalf("write %d: err = %v", k, err)
		}
	}
}

func TestEverySaveErrorEndsTheRescue(t *testing.T) {
	saves := 0
	d := everyPass()
	if _, err := Run(context.Background(), d, &image{data: make([]byte, d.size)}, NewMap(d.size), everyPassConfig(), clock(),
		func(*Map) error { saves++; return nil }, nil); err != nil {
		t.Fatal(err)
	}
	broken := errors.New("disk full")
	for k := 1; k <= saves; k++ {
		d, n := everyPass(), 0
		_, err := Run(context.Background(), d, &image{data: make([]byte, d.size)}, NewMap(d.size), everyPassConfig(), clock(),
			func(*Map) error {
				if n++; n >= k {
					return broken
				}
				return nil
			}, nil)
		if !errors.Is(err, broken) {
			t.Fatalf("save %d: err = %v", k, err)
		}
	}
}

func TestSaveErrorEndsTheRescue(t *testing.T) {
	d := newDisk(64)
	broken := errors.New("disk full")
	_, err := Run(context.Background(), d, &image{data: make([]byte, d.size)}, NewMap(d.size), cfg(), clock(),
		func(*Map) error { return broken }, nil)
	if !errors.Is(err, broken) {
		t.Fatalf("err = %v", err)
	}
}

func TestMapIsSavedDuringLongPasses(t *testing.T) {
	d := newDisk(64)
	c := cfg()
	c.SaveEvery = 5 * time.Millisecond // the clock advances 1 ms per call
	saves := 0
	_, err := Run(context.Background(), d, &image{data: make([]byte, d.size)}, NewMap(d.size), c, clock(),
		func(*Map) error { saves++; return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if saves <= 5 {
		t.Errorf("%d saves, want regular saves during the pass", saves)
	}
}

func TestEventsReportProgress(t *testing.T) {
	d := newDisk(64)
	d.bad[30*bs] = true
	var events []Event
	_, err := Run(context.Background(), d, &image{data: make([]byte, d.size)}, NewMap(d.size), cfg(), clock(), nil,
		func(e Event) { events = append(events, e) })
	if err != nil {
		t.Fatal(err)
	}
	first, last := events[0], events[len(events)-1]
	if first.Phase != PhaseCopy || first.Rescued != 8*bs || first.Rate <= 0 || first.ETA <= 0 || first.Total != d.size {
		t.Errorf("first event %+v", first)
	}
	if last.Rescued != d.size-bs || last.Bad != bs || last.Pending != 0 || last.Errors == 0 {
		t.Errorf("last event %+v", last)
	}
	phases := map[Phase]bool{}
	for _, e := range events {
		phases[e.Phase] = true
	}
	if !phases[PhaseCopy] || !phases[PhaseScrape] {
		t.Errorf("phases %v", phases)
	}
}

func TestValidate(t *testing.T) {
	for _, tc := range []struct {
		c    Config
		size int64
		want string
	}{
		{Config{BlockSize: 0}, 4096, "block size"},
		{Config{BlockSize: 3}, 4096, "block size"},
		{Config{BlockSize: 512}, 1000, "multiple of the block size"},
		{Config{BlockSize: 512}, 256, "multiple of the block size"},
		{Config{BlockSize: 512, ReadLen: 700}, 4096, "read length"},
		{Config{BlockSize: 512, Retries: -1}, 4096, "retries"},
		{Config{BlockSize: 512, Retries: 101}, 4096, "retries"},
		{Config{BlockSize: 512, MaxSkip: -1}, 4096, "skip"},
	} {
		err := tc.c.Validate(tc.size)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v / %d: %v, want %q", tc.c, tc.size, err, tc.want)
		}
		if _, rerr := Run(context.Background(), newDisk(8), &image{}, NewMap(tc.size), tc.c, nil, nil, nil); rerr == nil {
			t.Errorf("Run accepted %+v", tc.c)
		}
	}
	if err := (Config{BlockSize: 512, ReadLen: 4096, Retries: 3}).Validate(8192); err != nil {
		t.Error(err)
	}
}

func TestDefaults(t *testing.T) {
	// Real clock, default read length, skip and save interval.
	d := newDisk(4096)
	d.bad[4000*bs] = true
	m := NewMap(d.size)
	res, err := Run(context.Background(), d, &image{data: make([]byte, d.size)}, m, Config{BlockSize: bs}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Bad != bs || !res.Complete() {
		t.Fatalf("result %+v", res)
	}
}

func TestPhaseNames(t *testing.T) {
	names := []string{"copy", "reverse", "scrape", "retry", "finished"}
	for p := PhaseCopy; p <= PhaseFinished; p++ {
		if p.String() != names[p] {
			t.Errorf("%d = %q", p, p.String())
		}
	}
}
