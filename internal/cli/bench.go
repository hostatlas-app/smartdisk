// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/bench"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

const benchUsage = "Usage: sudo smartdisk bench [<disk>] [-seconds N] [-no-write]"

// MinScratch is the smallest test file worth writing.
const MinScratch = 64 << 20

// benchFlags adds the flags of bench.
func benchFlags(fs *flag.FlagSet) (seconds *int, noWrite *bool) {
	return fs.Int("seconds", int(bench.Defaults.Duration.Seconds()), "seconds per test (1–60)"),
		fs.Bool("no-write", false, "only the read tests – no test file is written")
}

// benchPlace is where the write tests write their file.
type benchPlace struct {
	volume disk.Volume
	size   int64
	skip   string // why there are no write tests
}

// benchPlace picks the mounted volume of the disk with the most free space;
// the test file takes a quarter of it, at most 1 GiB.
func (a *App) benchPlace(ctx context.Context, d *disk.Disk, noWrite bool) benchPlace {
	if noWrite {
		return benchPlace{skip: "not run (-no-write)"}
	}
	var best benchPlace
	var free int64 = -1
	for _, v := range a.visibleVolumes(ctx, d) {
		if v.MountPoint == "" || v.System() {
			continue
		}
		loc, err := a.Sys.Location(ctx, v.MountPoint)
		if err == nil && loc.Free > free {
			best, free = benchPlace{volume: v}, loc.Free
		}
	}
	switch {
	case free < 0:
		return benchPlace{skip: "no mounted volume on the disk to write a test file to"}
	case free/4 < MinScratch:
		return benchPlace{skip: fmt.Sprintf("not enough free space on “%s” for a test file", best.volume.Name)}
	}
	best.size = min(bench.Defaults.FileSize, free/4) &^ (bench.SeqBlock - 1)
	return best
}

// runBench measures the disk; the write tests run in a test file that is
// removed afterwards.
func (a *App) runBench(ctx context.Context, d *disk.Disk, seconds int, place benchPlace, progress func(bench.Event)) (*bench.Result, benchPlace, error) {
	dev, err := a.Sys.OpenRaw(d)
	if err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) {
			err = fmt.Errorf("%w – macOS needs Full Disk Access for raw access to this disk", err)
		}
		return nil, place, err
	}
	defer dev.Close()
	cfg := bench.Config{Size: d.Size, BlockSize: d.BlockSize, Duration: time.Duration(seconds) * time.Second}
	var scratch RawWritable
	if place.skip == "" {
		scratch, err = a.Sys.CreateScratch(place.volume.MountPoint)
		if err != nil {
			place.skip = "the test file could not be created: " + err.Error()
		} else {
			cfg.FileSize = place.size
		}
	}
	rnd := rand.New(rand.NewPCG(uint64(a.Now().UnixNano()), 0x5eed)) //nolint:gosec // G404: test positions and data, not secrets
	var res *bench.Result
	if scratch != nil {
		res, err = bench.Run(ctx, dev, scratch, cfg, a.Now, rnd, progress)
		if cerr := scratch.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("removing the test file: %w", cerr)
		}
	} else {
		res, err = bench.Run(ctx, dev, nil, cfg, a.Now, rnd, progress)
	}
	return res, place, err
}

func benchExit(res *bench.Result) int {
	if res.Interrupted {
		return 130
	}
	for _, m := range res.Tests {
		if m.Err != nil {
			return 1
		}
	}
	return 0
}

func (a *App) cmdBench(ctx context.Context, args []string) int {
	fs := a.newFlags("bench", benchUsage)
	seconds, noWrite := benchFlags(fs)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) > 1 || (len(pos) == 0 && !a.Interactive) || *seconds < 1 || *seconds > 60 {
		fs.Usage()
		return 2
	}
	if a.needRoot("The benchmark needs root privileges for raw device access", "bench "+strings.Join(args, " ")) {
		return 1
	}
	d, err := a.pickOne(ctx, pos)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		return a.fail(err)
	}
	p := a.out()
	p.Header(fmt.Sprintf("Benchmark %s · %s · %s", d.ID, d.Model, term.Bytes(float64(d.Size))))
	a.println(a.paint(term.Dim, "  Reads run on the disk itself and never write; writes go to a test file that is removed\n"+
		"  afterwards. One request at a time. Press Ctrl-C to stop."))
	a.println()

	pr := &progress{a: a}
	res, place, err := a.runBench(ctx, d, *seconds, a.benchPlace(ctx, d, *noWrite), func(e bench.Event) {
		pr.show(false, "  %s: %3.0f %%  %s", e.Test.Title(), e.Fraction*100, term.MBps(e.BytesPerSecond))
	})
	pr.clear()
	if res == nil {
		return a.fail(err)
	}
	if res.Interrupted {
		a.println(a.paint(term.Yellow, "  Stopped – the result only covers the tests that ran."))
	}
	for _, m := range res.Tests {
		value := term.Pad(term.MBps(m.BytesPerSecond()), 12)
		if m.Test == bench.RandRead || m.Test == bench.RandWrite {
			value += fmt.Sprintf("  %s IOPS  avg %.2f ms", term.Thousands(int64(m.IOPS())), ms(m.AvgLatency()))
		}
		if m.Err != nil {
			value += a.paint(term.Red, "  stopped: "+m.Err.Error())
		}
		p.Row(m.Test.Title(), value)
	}
	if place.skip != "" {
		p.Row("Write tests", a.paint(term.Dim, place.skip))
	} else {
		p.Row("Write tests", fmt.Sprintf("in a %s test file on “%s”, removed afterwards", term.Bytes(float64(place.size)), place.volume.Name))
	}
	if c := connection(d, res); c != "" {
		p.Row("Connection", c)
	}
	if err != nil {
		p.Row("Note", a.paint(term.Yellow, err.Error()))
	}
	a.println()
	return benchExit(res)
}

// connection says when the USB connection sets the speed.
func connection(d *disk.Disk, res *bench.Result) string {
	m, ok := res.Get(bench.SeqRead)
	if d.USB == nil || !ok {
		return ""
	}
	return bench.Bottleneck(d.USB.Speed, m.BytesPerSecond())
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func newBench(d *disk.Disk, res *bench.Result, place benchPlace) *api.Bench {
	b := &api.Bench{Tests: []api.BenchTest{}, Interrupted: res.Interrupted, WriteSkipped: place.skip, Connection: connection(d, res)}
	if place.skip == "" {
		b.WriteVolume, b.WriteBytes = place.volume.Name, place.size
	}
	for _, m := range res.Tests {
		t := api.BenchTest{Test: string(m.Test), Title: m.Test.Title(), BytesPerSecond: m.BytesPerSecond(), IOPS: m.IOPS(),
			AvgLatencyMs: ms(m.AvgLatency()), MaxLatencyMs: ms(m.MaxLatency), Bytes: m.Bytes, Seconds: m.Elapsed.Seconds()}
		if m.Err != nil {
			t.Error = m.Err.Error()
		}
		b.Tests = append(b.Tests, t)
	}
	return b
}

func (a *App) jsonBench(ctx context.Context, args []string) int {
	s := api.NewStream(a.Stdout)
	fs := a.jsonFlags("bench")
	seconds, noWrite := benchFlags(fs)
	pos, err := parseInterspersed(fs, args)
	if err != nil || *seconds < 1 || *seconds > 60 {
		return a.streamFail(s, errors.New("usage: smartdisk bench --json <disk> [-seconds 1–60] [-no-write]"), 2)
	}
	d, code := a.streamDisk(s, pos, "bench")
	if d == nil {
		return code
	}
	if !a.root() {
		return a.streamFail(s, errors.New("the benchmark needs administrator rights for raw device access"), 1)
	}
	var last time.Time
	lastTest := bench.Test("")
	res, place, err := a.runBench(ctx, d, *seconds, a.benchPlace(ctx, d, *noWrite), func(e bench.Event) {
		if now := a.Now(); e.Test != lastTest || e.Fraction == 1 || now.Sub(last) >= ProgressInterval {
			last, lastTest = now, e.Test
			s.Emit(api.Event{Type: "progress", Phase: string(e.Test), Label: e.Test.Title(), BytesPerSecond: e.BytesPerSecond,
				Sample: e.Index + 1, Samples: e.Count, Percent: (float64(e.Index) + e.Fraction) * 100 / float64(e.Count)})
		}
	})
	if res == nil {
		return a.streamFail(s, err, 1)
	}
	if err != nil {
		s.Emit(api.Event{Type: "step", Message: err.Error()})
	}
	s.Emit(api.Event{Type: "result", Bench: newBench(d, res, place)})
	return benchExit(res)
}
