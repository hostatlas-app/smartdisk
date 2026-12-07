// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/sat/sattest"
	"github.com/hostatlas-app/smartdisk/internal/smart"
	"github.com/hostatlas-app/smartdisk/internal/term"
	"github.com/hostatlas-app/smartdisk/internal/update"
)

func ptr[T any](v T) *T { return &v }

// ---- fake platform ---------------------------------------------------------------

type rawDisk struct {
	*bytes.Reader
	buf     []byte // what the reader reads
	reads   int
	closed  bool
	fail    map[int64]error
	slow    map[int64]time.Duration
	advance func(time.Duration)
}

func (r *rawDisk) data() []byte { return r.buf }

func (r *rawDisk) ReadAt(p []byte, off int64) (int, error) {
	r.reads++
	if d := r.slow[off]; d > 0 {
		r.advance(d)
	}
	if err := r.fail[off]; err != nil {
		return 0, err
	}
	return r.Reader.ReadAt(p, off)
}

func (r *rawDisk) Close() error { r.closed = true; return nil }

type fakeSys struct {
	t        *testing.T
	disks    []*disk.Disk
	data     map[string]*smart.Data
	readErr  map[string]error
	reads    map[string][]*smart.Data // queued answers (self-test progress)
	usbReady error
	adapter  *sattest.Adapter
	usbErr   error
	sessions int
	started  []string
	startErr error
	raw      *rawDisk
	rawErr   error
	brew     string
	calls    []string
	onRead   func(id string) // called on every ReadSMART
	// bench
	scratch    *rwDisk
	scratchErr error
	onScratch  func(interface{ setCloseErr(error) })
	// repair, capacity
	rw        *rwDisk
	rwErr     error
	stick     *fakeStick // used instead of rw when set
	formats   []string
	formatErr error
	volumes   map[string][]disk.Volume
	// rescue
	locations   map[string]cli.Location // per folder, else location
	location    cli.Location
	locationErr error
	unmountErr  error
	volumeCalls []string
}

func (f *fakeSys) Volumes() sat.Volumes { return fakeVolumes{f} }

func (f *fakeSys) CreateScratch(dir string) (cli.RawWritable, error) {
	f.calls = append(f.calls, "scratch "+dir)
	if f.scratchErr != nil {
		return nil, f.scratchErr
	}
	f.scratch = newRWDisk(96 << 20)
	if f.onScratch != nil {
		f.onScratch(f.scratch)
	}
	return f.scratch, nil
}

func (f *fakeSys) OpenRawWrite(*disk.Disk) (cli.RawWritable, error) {
	if f.rwErr != nil {
		return nil, f.rwErr
	}
	if f.stick != nil {
		return f.stick, nil
	}
	return f.rw, nil
}

func (f *fakeSys) DiskVolumes(_ context.Context, id string) ([]disk.Volume, error) {
	if v, ok := f.volumes[id]; ok {
		return v, nil
	}
	return nil, errors.New("diskutil: no such disk")
}

func (f *fakeSys) Format(id string, spec disk.FormatSpec) error {
	f.formats = append(f.formats, fmt.Sprintf("%s %d", id, spec.Size))
	if spec.FS != disk.ExFAT || spec.Name != "Untitled" {
		f.formats[len(f.formats)-1] += fmt.Sprintf(" %s %q", spec.FS, spec.Name)
	}
	return f.formatErr
}

// fakeStick stores real bytes; writes beyond wrap around onto the start,
// like a counterfeit USB stick.
type fakeStick struct {
	data   []byte
	closed bool
	ignore bool // acknowledges writes but keeps the old data
}

func (s *fakeStick) WriteAt(p []byte, off int64) (int, error) {
	if s.ignore {
		return len(p), nil
	}
	for i := range p {
		s.data[(off+int64(i))%int64(len(s.data))] = p[i]
	}
	return len(p), nil
}

func (s *fakeStick) ReadAt(p []byte, off int64) (int, error) {
	for i := range p {
		p[i] = s.data[(off+int64(i))%int64(len(s.data))]
	}
	return len(p), nil
}

func (s *fakeStick) Close() error { s.closed = true; return nil }

// rwDisk is a disk with unreadable 512-byte sectors that a write repairs
// unless they are stuck.
type rwDisk struct {
	data     []byte
	bad      map[int64]bool
	stuck    map[int64]bool
	writes   []int64
	werr     error
	closed   bool
	closeErr error
}

func newRWDisk(size int64, bad ...int64) *rwDisk {
	d := &rwDisk{data: bytes.Repeat([]byte{0xAB}, int(size)), bad: map[int64]bool{}, stuck: map[int64]bool{}}
	for _, b := range bad {
		d.bad[b] = true
	}
	return d
}

func (d *rwDisk) ReadAt(p []byte, off int64) (int, error) {
	for s := off - off%512; s < off+int64(len(p)); s += 512 {
		if d.bad[s] {
			return 0, errors.New("input/output error")
		}
	}
	return copy(p, d.data[off:]), nil
}

func (d *rwDisk) WriteAt(p []byte, off int64) (int, error) {
	d.writes = append(d.writes, off)
	if d.werr != nil {
		return 0, d.werr
	}
	copy(d.data[off:], p)
	for s := off; s < off+int64(len(p)); s += 512 {
		if !d.stuck[s] {
			delete(d.bad, s)
		}
	}
	return len(p), nil
}

func (d *rwDisk) setCloseErr(err error) { d.closeErr = err }

func (d *rwDisk) Close() error { d.closed = true; return d.closeErr }

func (f *fakeSys) Location(_ context.Context, dir string) (cli.Location, error) {
	f.calls = append(f.calls, "location "+filepath.Base(dir))
	if l, ok := f.locations[dir]; ok {
		return l, nil
	}
	return f.location, f.locationErr
}

type fakeVolumes struct{ f *fakeSys }

func (v fakeVolumes) Unmount(id string) error {
	v.f.volumeCalls = append(v.f.volumeCalls, "unmount "+id)
	return v.f.unmountErr
}

func (v fakeVolumes) Mount(id string) error {
	v.f.volumeCalls = append(v.f.volumeCalls, "mount "+id)
	return nil
}

func (f *fakeSys) ListDisks(context.Context) ([]*disk.Disk, error) {
	if f.disks == nil {
		return nil, errors.New("diskutil failed")
	}
	return f.disks, nil
}

func (f *fakeSys) GetDisk(_ context.Context, id string) (*disk.Disk, error) {
	id, err := disk.NormalizeID(id)
	if err != nil {
		return nil, err
	}
	for _, d := range f.disks {
		if d.ID == disk.WholeDisk(id) {
			return d, nil
		}
	}
	return nil, fmt.Errorf("disk %s not found", id)
}

func (f *fakeSys) ReadSMART(_ context.Context, d *disk.Disk) (*smart.Data, error) {
	f.calls = append(f.calls, "read "+d.ID)
	if f.onRead != nil {
		f.onRead(d.ID)
	}
	if q := f.reads[d.ID]; len(q) > 0 {
		f.reads[d.ID] = q[1:]
		return q[0], nil
	}
	if err := f.readErr[d.ID]; err != nil {
		return nil, err
	}
	return f.data[d.ID], nil
}

func (f *fakeSys) StartSelfTest(d *disk.Disk, sub byte) error {
	f.started = append(f.started, fmt.Sprintf("%s:%d", d.ID, sub))
	return f.startErr
}

func (f *fakeSys) USBReady() error { return f.usbReady }

func (f *fakeSys) USBSession(d *disk.Disk, logf func(string, ...any), fn func(*sat.Device) error) error {
	f.sessions++
	if f.usbErr != nil {
		return f.usbErr
	}
	logf("Ejecting %s …", d.ID)
	return fn(f.adapter.Device())
}

func (f *fakeSys) OpenRaw(*disk.Disk) (cli.RawDevice, error) {
	if f.rawErr != nil {
		return nil, f.rawErr
	}
	return f.raw, nil
}

func (f *fakeSys) Info() cli.SystemInfo {
	return cli.SystemInfo{OS: "macOS 26.1 (25B78)", Kernel: "25.1.0", Hardware: "Mac16,1 · Apple M4", Hostname: "test-mac.local"}
}

func (f *fakeSys) Components(db *drivedb.DB) []cli.Component {
	return []cli.Component{
		{Name: "IOKit SMART", Status: "built in", Detail: "NVMe and SATA", OK: true},
		{Name: "libusb", Status: "not installed", Detail: "smartdisk install libusb"},
	}
}

func (f *fakeSys) Brew() string { return f.brew }

// ---- fixtures ----------------------------------------------------------------------

// nvmeFixture is absolute so tests may change the working directory.
var nvmeFixture, _ = filepath.Abs("../smart/testdata/smartctl-nvme.json")

func nvmeData(t *testing.T) *smart.Data {
	b, err := os.ReadFile(nvmeFixture)
	if err != nil {
		t.Fatal(err)
	}
	var d smart.Data
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	d.Source = "macOS IOKit"
	return &d
}

func elementsData(t *testing.T) *smart.Data {
	raw := sattest.ElementsSectors(t)
	d, err := ata.Decode(ata.Sectors{Identify: raw[ata.RawIdentify], SmartData: raw[ata.RawSmartData],
		Thresholds: raw[ata.RawThresholds], SelfTestLog: raw[ata.RawSelfTestLog], ErrorLog: raw[ata.RawErrorLog]}, drivedb.New(""))
	if err != nil {
		t.Fatal(err)
	}
	d.Source = "macOS IOKit"
	return d
}

var (
	ssdDisk = &disk.Disk{ID: "disk0", Model: "APPLE SSD AP0512Z", Protocol: "Apple Fabric", SMARTStatus: "Verified",
		Size: 500277792768, BlockSize: 4096, Internal: true, SolidState: ptr(true)}
	sataDisk = &disk.Disk{ID: "disk1", Model: "WDC WD120EDBZ-11B1HA0", Protocol: "SATA", SMARTStatus: "Verified",
		Size: 12000105070592, BlockSize: 512, Internal: true, SolidState: ptr(false)}
	elementsDisk = &disk.Disk{ID: "disk12", Model: "Elements 25A3", Protocol: "USB", SMARTStatus: "Not Supported",
		Size: 12000105070592, BlockSize: 512, USB: &disk.USB{Vendor: "Western Digital", Product: "Elements 25A3",
			Serial: "35514736354D3746", VendorID: 0x1058, ProductID: 0x25a3, Speed: 3}}
	// asmediaDisk is an SSD behind a USB-to-NVMe adapter smartdisk cannot pass SMART through.
	asmediaDisk = &disk.Disk{ID: "disk4", Model: "ASM2362", Protocol: "USB", SMARTStatus: "Not Supported",
		Size: 1000204886016, BlockSize: 512, SolidState: ptr(true), USB: &disk.USB{Vendor: "ASMedia", Product: "ASM2362",
			VendorID: 0x174c, ProductID: 0x2362, Speed: 4}}
	// realtekDisk is an SSD behind a Realtek RTL9210 (NVMe pass-through).
	realtekDisk = &disk.Disk{ID: "disk6", Model: "RTL9210B-CG", Protocol: "USB", SMARTStatus: "Not Supported",
		Size: 1000204886016, BlockSize: 512, SolidState: ptr(true), USB: &disk.USB{Vendor: "Realtek", Product: "RTL9210B-CG",
			VendorID: 0x0bda, ProductID: 0x9210, Speed: 4}}
)

// ---- fake cloud ----------------------------------------------------------------

type fakeCloud struct {
	srv       *httptest.Server
	mu        sync.Mutex
	uploads   [][]byte
	status    int // forced status for uploads
	badSum    bool
	duplicate bool
	reports   map[string]string
	drives    map[string]string
	requests  []string
	// knowsTestDrive answers the history lookup of elementsData's drive.
	knowsTestDrive bool
}

func newFakeCloud(t *testing.T) *fakeCloud {
	c := &fakeCloud{reports: map[string]string{}, drives: map[string]string{}}
	c.srv = httptest.NewServer(http.HandlerFunc(c.serve))
	t.Cleanup(c.srv.Close)
	return c
}

const historyJSON = `{"drive_id":"HD-CVSBR-38SFH","url":"https://smartdisk.cloud/d/HD-CVSBR-38SFH","model":"WDC WD120EDBZ-11B1HA0",
"serial":"5QG65M7F","count":2,"reports":[
{"id":"HA-Y6CN7-BY2PP","created_at":"2026-11-09T20:00:00Z","health":"GOOD","power_on_hours":4505,"power_cycles":919,"reallocated":0,"flags":[]},
{"id":"HA-XKSCQ-3D87R","created_at":"2026-11-08T20:00:00Z","health":"CAUTION","power_on_hours":null,"power_cycles":919,"reallocated":0,"flags":["power_on_hours_decreased","something_new"]},
{"id":"HA-AAAAA-BBBBB","created_at":"2026-11-07T20:00:00Z","health":"BAD","power_on_hours":10,"power_cycles":1,"reallocated":800,"flags":[]},
{"id":"HA-CCCCC-DDDDD","created_at":"2026-11-06T20:00:00Z","health":"UNKNOWN","power_on_hours":null,"power_cycles":null,"reallocated":null,"flags":[]}]}`

const reportJSON = `{"id":"HA-XKSCQ-3D87R","drive_id":"HD-CVSBR-38SFH","created_at":"2026-11-09T20:01:02.345Z",
"drive":{"model":"WDC WD120EDBZ-11B1HA0","serial":"5QG65M7F","firmware":"81.00A81","capacity_bytes":12000105070592,"protocol":"ATA","transport":"USB"},
"summary":{"health":"GOOD","power_on_hours":4505,"power_cycles":919,"temperature_c":37,"reallocated":0,"pending":0,"uncorrectable":null},
"flags":["firmware_changed"],"source":"USB (ATA PASS-THROUGH)","sha256":"abc",
"links":{"page":"https://smartdisk.cloud/r/HA-XKSCQ-3D87R","raw":"https://smartdisk.cloud/r/HA-XKSCQ-3D87R/raw","drive":"https://smartdisk.cloud/d/HD-CVSBR-38SFH","history":""}}`

func (c *fakeCloud) serve(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests = append(c.requests, r.Method+" "+r.URL.RequestURI())
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/reports":
		body, _ := io.ReadAll(r.Body)
		c.uploads = append(c.uploads, body)
		sum := sha256.Sum256(body)
		res := map[string]any{"id": fmt.Sprintf("HA-TEST%d-00000", len(c.uploads)), "url": "https://smartdisk.cloud/r/x",
			"drive_id": "HD-TEST0-00000", "drive_url": "https://smartdisk.cloud/d/x", "sha256": hex.EncodeToString(sum[:]),
			"created_at": "2026-11-11T12:00:00Z", "flags": []string{"capacity_changed"},
			"drive": map[string]any{"reports": len(c.uploads), "first_seen": "2026-11-01T08:00:00Z"}}
		if c.duplicate {
			res["duplicate"] = true
		}
		if c.badSum {
			res["sha256"] = "0000"
		}
		switch c.status {
		case http.StatusTooManyRequests:
			w.WriteHeader(c.status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "daily limit", "latest": res})
			return
		case 0:
			w.WriteHeader(http.StatusCreated)
		default:
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(`{"error":"server unhappy"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(res)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/erasures":
		body, _ := io.ReadAll(r.Body)
		c.uploads = append(c.uploads, body)
		if c.status != 0 {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(`{"error":"server unhappy"}`))
			return
		}
		sum := sha256.Sum256(body)
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "HE-TEST1-00000", "url": "https://smartdisk.cloud/e/HE-TEST1-00000",
			"drive_id": "HD-TEST0-00000", "drive_url": "https://smartdisk.cloud/d/HD-TEST0-00000",
			"sha256": hex.EncodeToString(sum[:]), "duplicate": c.duplicate, "result": "clean"})
	case r.URL.Path == "/v1/reports/HA-XKSCQ-3D87R":
		_, _ = w.Write([]byte(reportJSON))
	case r.URL.Path == "/v1/drives/HD-CVSBR-38SFH",
		r.URL.Path == "/v1/drives" && r.URL.Query().Get("serial") == "5QG65M7F",
		r.URL.Path == "/v1/drives" && r.URL.Query().Get("serial") == "TESTSERIAL01" && c.knowsTestDrive:
		_, _ = w.Write([]byte(historyJSON))
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"report not found"}`))
	}
}

// ---- app ---------------------------------------------------------------------------

type harness struct {
	app    *cli.App
	sys    *fakeSys
	cloud  *fakeCloud
	stdout *bytes.Buffer
	stderr *bytes.Buffer
	runs   []string
	runErr error
	output map[string]string
	step   time.Duration // clock advance per Now() call
	clock  time.Time
	mu     sync.Mutex
}

func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	h.clock = h.clock.Add(d)
	h.mu.Unlock()
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, cloud: newFakeCloud(t), output: map[string]string{}}
	h.sys = &fakeSys{t: t,
		disks:   []*disk.Disk{ssdDisk, sataDisk, elementsDisk, asmediaDisk},
		data:    map[string]*smart.Data{"disk0": nvmeData(t), "disk1": elementsData(t)},
		readErr: map[string]error{"disk12": errors.New("no SMART-capable driver for this disk"), "disk4": errors.New("no SMART-capable driver for this disk")},
		reads:   map[string][]*smart.Data{},
		adapter: sattest.New(t),
		brew:    "/opt/homebrew/bin/brew",
	}
	h.clock = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	h.step = time.Millisecond
	h.app = &cli.App{
		Stdin: strings.NewReader(""), Stdout: h.stdout, Stderr: h.stderr,
		Prog: "smartdisk", Euid: 501,
		Getenv:     func(k string) string { return map[string]string{"SUDO_USER": "alice"}[k] },
		Executable: func() (string, error) { return "/usr/local/bin/smartdisk", nil },
		Now: func() time.Time { // ticks h.step per call, so durations are never zero
			h.mu.Lock()
			defer h.mu.Unlock()
			h.clock = h.clock.Add(h.step)
			return h.clock
		},
		Sys:    h.sys,
		DB:     func() *drivedb.DB { return drivedb.New("") },
		Cloud:  cloud.New(h.cloud.srv.URL, "smartdisk-test"),
		Update: update.New("http://127.0.0.1:1", "smartdisk-test", "darwin/arm64"),
		Run: func(name string, args ...string) error {
			h.runs = append(h.runs, strings.Join(append([]string{name}, args...), " "))
			return h.runErr
		},
		Output: func(name string, args ...string) ([]byte, error) {
			key := strings.Join(append([]string{name}, args...), " ")
			if v, ok := h.output[key]; ok {
				return []byte(v), nil
			}
			return nil, errors.New("exit status 1")
		},
		Version: "v0.5.0", GOOS: "darwin", GOARCH: "arm64",
	}
	return h
}

func (h *harness) interactive(input string) *harness {
	h.app.Interactive = true
	h.app.Stdin = strings.NewReader(input)
	return h
}

func (h *harness) root() *harness {
	h.app.Euid = 0
	return h
}

func (h *harness) run(args ...string) int {
	return h.app.Main(context.Background(), args)
}

// runCancelled runs with an already canceled context (Ctrl-C).
func (h *harness) runCancelled(args ...string) int {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return h.app.Main(ctx, args)
}

func (h *harness) out() string { return term.StripANSI(h.stdout.String()) }
func (h *harness) err() string { return term.StripANSI(h.stderr.String()) }

func (h *harness) expect(t *testing.T, code, want int, stdout, stderr []string) {
	t.Helper()
	if code != want {
		t.Errorf("exit %d, want %d\nstdout:\n%s\nstderr:\n%s", code, want, h.out(), h.err())
	}
	for _, s := range stdout {
		if !strings.Contains(h.out(), s) {
			t.Errorf("stdout lacks %q:\n%s", s, h.out())
		}
	}
	for _, s := range stderr {
		if !strings.Contains(h.err(), s) {
			t.Errorf("stderr lacks %q:\n%s", s, h.err())
		}
	}
}
