// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package cli_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

var updateGolden = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from %s:\n%s", name, path, got)
	}
}

// ---- dispatch ------------------------------------------------------------------

func TestHelpAndVersion(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("--help"), 0, nil, []string{"smartdisk v0.5.0 – disk health check for macOS", "smartdisk lookup <report-id>"})
	golden(t, "help", h.err())

	h = newHarness(t)
	h.app.Commit, h.app.Date = "abc1234", "2026-11-11"
	h.expect(t, h.run("--version"), 0, []string{"smartdisk v0.5.0 (abc1234, 2026-11-11)\n" + cli.Copyright}, nil)

	h = newHarness(t)
	h.app.Commit = "abc1234"
	if h.app.VersionString() != "v0.5.0 (abc1234)" {
		t.Errorf("version %q", h.app.VersionString())
	}

	h = newHarness(t)
	h.expect(t, h.run("frobnicate"), 2, nil, []string{`Unknown command "frobnicate".`, "Usage:"})
}

func TestDiskAsCommand(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("/dev/rdisk0s2"), 0, []string{"disk0 · APPLE SSD AP0512Z", "Power-on hours"}, nil)
}

func TestList(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("ls"), 0, []string{"DEVICE", "disk12", "Western Digital Elements 25A3"}, nil)
	golden(t, "list", h.out())

	h = newHarness(t)
	h.sys.disks = nil
	h.expect(t, h.run("list"), 1, nil, []string{"Error: diskutil failed"})
}

// ---- info ------------------------------------------------------------------------

func TestInfoNonInteractive(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("info", "disk0", "disk12", "disk4"), 0, []string{
		"disk0 · APPLE SSD AP0512Z", "● GOOD",
		"disk12 · Elements 25A3", "Read SMART over USB: sudo smartdisk usb disk12",
		"disk4 · RTL9210B-CG", "Not readable over USB: USB-to-NVMe adapter (Realtek RTL9210)",
	}, nil)
	if strings.Contains(h.out(), "Upload") || len(h.cloud.uploads) != 0 {
		t.Error("non-interactive run asked about the upload")
	}
	_, usb, ok := strings.Cut(h.out(), "━━ disk12")
	if !ok {
		t.Fatal("no disk12 section")
	}
	golden(t, "info-usb", "━━ disk12"+usb)
}

func TestInfoAllWithoutTerminal(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run(), 0, []string{"disk0 ·", "disk1 ·", "disk12 ·", "disk4 ·"}, nil)
}

func TestInfoExitCodes(t *testing.T) {
	h := newHarness(t)
	bad := nvmeData(t)
	bad.SmartStatus = &smart.Status{Passed: false}
	h.sys.data["disk0"] = bad
	h.expect(t, h.run("info", "disk0"), 3, []string{"● BAD"}, nil)

	h = newHarness(t)
	warn := nvmeData(t)
	warn.NvmeLog.PercentageUsed = 95
	h.sys.data["disk0"] = warn
	h.expect(t, h.run("info", "disk0"), 4, []string{"● CAUTION"}, nil)

	h = newHarness(t)
	h.expect(t, h.run("info", "disk9"), 1, nil, []string{"Error: disk disk9 not found"})
}

func TestInfoPickerAndUpload(t *testing.T) {
	h := newHarness(t).interactive("x\n9\n1\ny\n")
	h.expect(t, h.run(), 0, []string{
		"1)  disk0", "Choose a disk [1-4], several separated by spaces, Enter = all, q = quit:",
		`"x" is not valid`, "there is no 9 – please enter 1 to 4",
		"Upload this check to the HostAtlas SmartDisk Cloud? [y/N]",
		"Upload                  ● stored", "Cloud report ID         HA-TEST1-00000",
		"Cloud history           1 report(s) for this drive, first on 2026-11-01",
		"Cloud warning           capacity differs from an earlier report",
	}, nil)
	if len(h.cloud.uploads) != 1 {
		t.Fatalf("%d uploads", len(h.cloud.uploads))
	}
	var p struct {
		Client  map[string]string
		Disk    struct{ Model, Serial string }
		Summary struct{ Health string }
	}
	if err := json.Unmarshal(h.cloud.uploads[0], &p); err != nil {
		t.Fatal(err)
	}
	if p.Disk.Serial != "TESTSERIAL0001" || p.Client["os"] != "macOS 26.1 (25B78)" || p.Client["version"] != "v0.5.0" || p.Summary.Health != "GOOD" {
		t.Errorf("payload %+v", p)
	}
	if strings.Contains(string(h.cloud.uploads[0]), "test-mac") {
		t.Error("host name in the upload")
	}
	// The drive ID is announced before the upload.
	if !strings.Contains(h.out(), "under HD-") {
		t.Error("drive ID not explained")
	}
}

func TestInfoPickerChoices(t *testing.T) {
	h := newHarness(t).interactive("q\n")
	h.expect(t, h.run("info"), 0, nil, nil)
	if len(h.sys.calls) != 0 {
		t.Error("quit read SMART")
	}

	h = newHarness(t).interactive("\nn\nn\n")
	h.app.Getenv = func(k string) string { return map[string]string{"SMARTDISK_NO_UPLOAD_PROMPT": "1"}[k] }
	h.expect(t, h.run("info"), 0, []string{"disk0 ·", "disk1 ·"}, nil)
	if strings.Contains(h.out(), "Upload this check") {
		t.Error("upload prompt despite SMARTDISK_NO_UPLOAD_PROMPT")
	}

	h = newHarness(t).interactive("") // EOF at the prompt
	h.expect(t, h.run("info"), 0, nil, nil)

	h = newHarness(t).interactive("")
	h.sys.disks = []*disk.Disk{}
	h.expect(t, h.run("info"), 1, nil, []string{"no physical disks found"})
}

func TestParseChoice(t *testing.T) {
	disks := []*disk.Disk{ssdDisk, sataDisk, elementsDisk}
	ids := func(ds []*disk.Disk) string {
		var s []string
		for _, d := range ds {
			s = append(s, d.ID)
		}
		return strings.Join(s, ",")
	}
	good := map[string]string{"1": "disk0", "3 1": "disk12,disk0", "2,2;disk1": "disk1", "disk12s2": "disk12", "/dev/rdisk0": "disk0"}
	for in, want := range good {
		got, err := cli.ParseChoice(in, disks)
		if err != nil || ids(got) != want {
			t.Errorf("%q: %s, %v", in, ids(got), err)
		}
	}
	for _, in := range []string{"0", "4", "-1", "disk9", "abc", ",,"} {
		if _, err := cli.ParseChoice(in, disks); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestOfferUSBSMART(t *testing.T) {
	// Non-root: re-runs itself through sudo.
	h := newHarness(t).interactive("2\n\n")
	h.sys.disks = []*disk.Disk{ssdDisk, elementsDisk}
	h.expect(t, h.run("info"), 0, []string{"Read SMART over USB now? The drive is briefly ejected. [Y/n]"}, nil)
	if len(h.runs) != 1 || h.runs[0] != "sudo /usr/local/bin/smartdisk usb disk12" {
		t.Errorf("runs %v", h.runs)
	}

	// Declined.
	h = newHarness(t).interactive("n\n")
	h.run("info", "disk12")
	if len(h.runs) != 0 || h.sys.sessions != 0 {
		t.Error("declined USB read ran")
	}

	// Root: reads directly, then asks about the upload (declined).
	h = newHarness(t).root().interactive("y\nn\n")
	h.expect(t, h.run("info", "disk12"), 0, []string{"Data source", "USB (ATA PASS-THROUGH)", "Upload this check"}, []string{"Ejecting disk12"})
	if h.sys.sessions != 1 {
		t.Errorf("%d sessions", h.sys.sessions)
	}

	// libusb missing / unsupported bridge: only a hint.
	h = newHarness(t).interactive("")
	h.sys.usbReady = errors.New("libusb not found")
	h.expect(t, h.run("info", "disk12"), 0, []string{"install libusb first: smartdisk install libusb"}, nil)
	h = newHarness(t).interactive("")
	h.expect(t, h.run("info", "disk4"), 0, []string{"USB-to-NVMe adapter (Realtek RTL9210) – SMART over USB is not supported for these yet."}, nil)

	h = newHarness(t).interactive("y\n")
	h.app.Executable = func() (string, error) { return "", errors.New("no executable") }
	h.expect(t, h.run("info", "disk12"), 0, nil, []string{"Error: no executable"})
}

// ---- usb ---------------------------------------------------------------------------

func TestUSBCommand(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("usb", "disk12"), 1, nil, []string{"needs root privileges", "sudo smartdisk usb disk12"})

	h = newHarness(t).root()
	h.expect(t, h.run("usb", "disk12"), 0, []string{"WDC WD120EDBZ-11B1HA0", "4,505 h", "● GOOD"}, []string{"Ejecting disk12", "done in"})

	h = newHarness(t).root()
	h.expect(t, h.run("usb", "disk0"), 1, nil, []string{"disk0 is not a USB disk – use: smartdisk info disk0"})

	h = newHarness(t).root()
	h.expect(t, h.run("usb", "disk4"), 1, []string{"RTL9210B-CG"}, []string{"SMART over USB failed: USB-to-NVMe adapter"})
	if h.sys.sessions != 0 {
		t.Error("unsupported bridge was detached")
	}

	h = newHarness(t).root()
	h.sys.usbErr = errors.New("eject failed (is the disk in use?)")
	h.expect(t, h.run("usb", "disk12"), 1, nil, []string{"SMART over USB failed: eject failed"})

	h = newHarness(t).root()
	h.sys.adapter.Reject = func([]byte) bool { return true }
	h.expect(t, h.run("usb", "disk12"), 1, nil, []string{"does not support ATA PASS-THROUGH"})

	h = newHarness(t).root()
	h.expect(t, h.run("usb", "a", "b"), 2, nil, []string{"Usage: sudo smartdisk usb [<disk>]"})
	h = newHarness(t).root()
	h.expect(t, h.run("usb"), 2, nil, []string{"Usage: sudo smartdisk usb <disk>"})

	h = newHarness(t).root().interactive("2\n")
	h.sys.disks = []*disk.Disk{ssdDisk, elementsDisk}
	h.expect(t, h.run("usb"), 0, []string{"Choose a disk [1-2], q = quit:"}, nil)
	h = newHarness(t).root().interactive("q\n")
	h.expect(t, h.run("usb"), 0, nil, nil)
	h = newHarness(t).root()
	h.expect(t, h.run("usb", "disk9"), 1, nil, []string{"not found"})
}

// ---- upload ---------------------------------------------------------------------

func TestUpload(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("upload", "disk0", "disk12"), 0, []string{"━━ disk0 · APPLE SSD AP0512Z", "● stored", "HA-TEST1-00000"},
		[]string{"disk12: skipped – USB disk; reading its SMART data needs: sudo smartdisk upload -usb disk12"})

	h = newHarness(t)
	h.expect(t, h.run("upload", "-usb", "disk12"), 1, nil, []string{"-usb needs root privileges"})

	h = newHarness(t).root()
	h.expect(t, h.run("upload", "disk12", "-usb", "-y"), 0, []string{"disk12 · WDC WD120EDBZ-11B1HA0", "● stored"}, nil)

	h = newHarness(t).interactive("n\n")
	h.expect(t, h.run("upload", "disk0"), 0, []string{"will be stored permanently in the HostAtlas SmartDisk Cloud (" + h.cloud.srv.URL + ")",
		"disk0  APPLE SSD AP0512Z  serial TESTSERIAL0001", "Nothing uploaded."}, nil)
	if len(h.cloud.uploads) != 0 {
		t.Error("uploaded after no")
	}

	h = newHarness(t).interactive("y\n")
	h.expect(t, h.run("upload", "disk0"), 0, []string{"● stored"}, nil)

	h = newHarness(t)
	h.cloud.status = 429
	h.expect(t, h.run("upload", "disk0"), 0, []string{"not stored again – daily limit for this drive reached",
		"daily limit for this drive reached (2 per 24 h)"}, nil)
	if strings.Contains(h.out(), "SHA-256") {
		t.Error("SHA-256 shown for a limited upload")
	}

	h = newHarness(t)
	h.cloud.status = 500
	h.expect(t, h.run("upload", "disk0"), 1, []string{"cloud: server unhappy (HTTP 500)"}, nil)

	h = newHarness(t)
	h.cloud.badSum = true
	h.expect(t, h.run("upload", "disk0"), 1, []string{"checksum mismatch"}, nil)

	h = newHarness(t)
	h.sys.data["disk0"] = &smart.Data{SmartStatus: &smart.Status{Passed: true}}
	h.expect(t, h.run("upload", "disk0"), 1, nil, []string{"disk0: skipped – the drive did not report a model and serial number"})

	h = newHarness(t)
	h.sys.readErr["disk0"] = errors.New("IOKit failed")
	h.expect(t, h.run("upload", "disk0"), 1, nil, []string{"disk0: skipped – IOKit failed"})

	h = newHarness(t)
	h.expect(t, h.run("upload", "-bogus"), 2, nil, []string{"Usage: smartdisk upload"})
	h = newHarness(t)
	h.expect(t, h.run("upload", "disk9"), 1, nil, []string{"not found"})
	h = newHarness(t).interactive("q\n")
	h.expect(t, h.run("upload"), 0, nil, nil)
}

// ---- lookup ---------------------------------------------------------------------

func TestLookup(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("lookup", "ha-xkscq-3d87r"), 0, []string{
		"HA-XKSCQ-3D87R · WDC WD120EDBZ-11B1HA0", "● GOOD", "Cloud warning           firmware differs from an earlier report",
		"Recorded                2026-11-09 20:01:02 UTC", "Capacity                12.0 TB", "Temperature             37 °C", "Original data",
	}, nil)
	if strings.Contains(h.out(), "Uncorrectable") {
		t.Error("null value printed")
	}
	golden(t, "lookup-report", h.out())

	h = newHarness(t)
	h.expect(t, h.run("lookup", "HD-CVSBR-38SFH"), 0, []string{"HD-CVSBR-38SFH · WDC WD120EDBZ-11B1HA0 · 2 report(s)",
		"2026-11-09  HA-Y6CN7-BY2PP  GOOD", "▲ power-on hours are lower than in an earlier report", "▲ something_new"}, nil)
	golden(t, "lookup-history", h.out())

	h = newHarness(t)
	h.expect(t, h.run("lookup", "WDC WD120EDBZ-11B1HA0", "5QG65M7F"), 0, []string{"2 report(s)"}, nil)
	if !strings.Contains(strings.Join(h.cloud.requests, ""), "model=WDC+WD120EDBZ-11B1HA0&serial=5QG65M7F") {
		t.Errorf("requests %v", h.cloud.requests)
	}

	h = newHarness(t)
	h.expect(t, h.run("lookup", "HA-00000-00000"), 1, nil, []string{"cloud: report not found (HTTP 404)"})
	h = newHarness(t)
	h.expect(t, h.run("lookup"), 2, nil, []string{"Usage: smartdisk lookup <report-id>"})
	h = newHarness(t)
	h.expect(t, h.run("lookup", "something"), 2, nil, nil)

	h = newHarness(t)
	h.cloud.srv.Close()
	h.expect(t, h.run("lookup", "HD-CVSBR-38SFH"), 1, nil, []string{"Error: "})
}

// ---- pdf ----------------------------------------------------------------------------

func TestPDF(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "report.pdf")
	h := newHarness(t)
	h.expect(t, h.run("pdf", "disk0", "disk12", "-o", out, "-cloud"), 0, []string{"PDF saved: " + out},
		[]string{"Reading disk0 …", "stored as HA-TEST1-00000"})
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"%PDF-1.", "Cloud report ID\\(s\\): HA-TEST1-00000", "not stored ", "test-mac.local",
		"/Author (HostAtlas Technologies LLC)", "/Creator (smartdisk v0.5.0)"} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("PDF lacks %q", want)
		}
	}

	// Default name, -usb without root, a failing upload.
	h = newHarness(t)
	wd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	h.cloud.status = 500
	h.expect(t, h.run("pdf", "disk0", "-usb", "-cloud"), 1, []string{"smartdisk-report-test-mac-20261111-1200.pdf"},
		[]string{"Note: -usb needs sudo", "at least one cloud upload failed"})
	if name := h.app.DefaultPDFName("Bob's Mac Pro.local"); !strings.HasPrefix(name, "smartdisk-report-Bob-s-Mac-Pro-") {
		t.Errorf("name %q", name)
	}

	h = newHarness(t)
	h.expect(t, h.run("pdf", "disk0", "-o", filepath.Join(dir, "missing", "x.pdf")), 1, nil, []string{"Error writing PDF"})
	h = newHarness(t)
	h.expect(t, h.run("pdf", "-o"), 2, nil, nil)
	h = newHarness(t)
	h.expect(t, h.run("pdf", "disk9"), 1, nil, []string{"not found"})
	h = newHarness(t).interactive("q\n")
	h.expect(t, h.run("pdf"), 0, nil, nil)

	// Exit code follows the worst disk; under sudo the file goes to the invoking user.
	h = newHarness(t).root()
	h.app.Getenv = func(k string) string {
		return map[string]string{"SUDO_UID": "notanumber", "SUDO_GID": "20"}[k]
	}
	bad := nvmeData(t)
	bad.SmartStatus = &smart.Status{Passed: false}
	h.sys.data["disk0"] = bad
	h.expect(t, h.run("pdf", "disk0", "-o", filepath.Join(dir, "bad.pdf")), 3, nil, nil)
}

// ---- --info ------------------------------------------------------------------------

func TestAbout(t *testing.T) {
	h := newHarness(t).root()
	h.expect(t, h.run("--info"), 0, []string{"━━ smartdisk v0.5.0", "Executable              /usr/local/bin/smartdisk",
		"Operating system        macOS 26.1 (25B78)", "Host name               test-mac.local", "Running as              root (via sudo from alice)",
		"IOKit SMART             ● built in", "libusb                  ○ not installed", "                          smartdisk install libusb", "disk12"}, nil)

	h = newHarness(t)
	h.sys.disks = nil
	h.expect(t, h.run("about"), 0, []string{"Running as              normal user", "Error                   diskutil failed"}, nil)
}

// ---- install --------------------------------------------------------------------

func TestInstall(t *testing.T) {
	h := newHarness(t)
	h.output["/opt/homebrew/bin/brew list --versions smartmontools"] = "smartmontools 7.5\n"
	h.output["/opt/homebrew/bin/brew list --versions libusb"] = "libusb 1.0.29\n"
	h.expect(t, h.run("install"), 0, []string{"smartmontools           ● installed  7.5", "libusb                  ● installed  1.0.29", "Everything is installed."}, nil)

	h = newHarness(t)
	h.output["/opt/homebrew/bin/brew list --versions smartmontools"] = "smartmontools 7.5\n"
	h.expect(t, h.run("install", "-y"), 0, []string{"libusb                  ○ missing", "$ /opt/homebrew/bin/brew install libusb", "Done."}, nil)
	if len(h.runs) != 1 || h.runs[0] != "/opt/homebrew/bin/brew install libusb" {
		t.Errorf("runs %v", h.runs)
	}

	h = newHarness(t).interactive("n\n")
	h.expect(t, h.run("install", "smartctl"), 0, []string{"Install smartmontools with Homebrew? [Y/n]", "Nothing installed."}, nil)

	h = newHarness(t).root()
	h.expect(t, h.run("install", "libusb", "-y"), 0, nil, nil)
	if len(h.runs) != 1 || h.runs[0] != "sudo -u alice -H /opt/homebrew/bin/brew install libusb" {
		t.Errorf("runs under sudo %v", h.runs)
	}

	h = newHarness(t).root()
	h.app.Getenv = func(string) string { return "" }
	h.expect(t, h.run("install", "all", "-y"), 1, nil, []string{"Homebrew cannot run as root"})

	h = newHarness(t)
	h.runErr = errors.New("exit status 1")
	h.expect(t, h.run("install", "-y"), 1, nil, []string{"Installation failed"})

	h = newHarness(t)
	h.sys.brew = ""
	h.expect(t, h.run("install"), 1, nil, []string{"Homebrew was not found", "https://brew.sh"})

	h = newHarness(t)
	h.expect(t, h.run("install", "wget"), 2, nil, []string{`Unknown package "wget"`})
	h = newHarness(t)
	h.expect(t, h.run("install", "-x"), 2, nil, nil)
}

// ---- read test ------------------------------------------------------------------

const MiB = 1 << 20

func rawSSD(h *harness, size int) {
	buf := make([]byte, size)
	h.sys.raw = &rawDisk{Reader: bytes.NewReader(buf), buf: buf, fail: map[int64]error{}, slow: map[int64]time.Duration{}, advance: h.advance}
	h.sys.disks[0] = &disk.Disk{ID: "disk0", Model: "APPLE SSD AP0512Z", Protocol: "Apple Fabric", Size: int64(size),
		BlockSize: 4096, Internal: true, SolidState: ptr(true)}
}

func TestReadTest(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("test", "disk0"), 1, nil, []string{"The read test needs root privileges for raw device access:\n  sudo smartdisk test disk0"})

	h = newHarness(t).root()
	rawSSD(h, 64*MiB)
	h.expect(t, h.run("test", "disk0", "-samples", "4", "-chunk", "1", "-seq", "0"), 0, []string{
		"Read test disk0 · APPLE SSD AP0512Z · 67.1 MB", "Read-only – nothing is written",
		"4 samples × 1 MiB", "Read errors             0", "Speed dips              not evaluated on SSDs",
		"● GOOD  no read errors, no slow reads"}, nil)
	if !h.sys.raw.closed {
		t.Error("device not closed")
	}

	// HDD full scan with a read error: BAD, exit 3, upload offered and declined.
	h = newHarness(t).root().interactive("n\n")
	rawSSD(h, 32*MiB)
	h.sys.disks[0].SolidState = ptr(false)
	h.sys.raw.fail[8*MiB] = errors.New("input/output error")
	h.expect(t, h.run("test", "disk0", "-full"), 3, []string{"Full scan", "Speed dips              0",
		"error at 8.4 MB (byte 8,388,608): input/output error", "● BAD", "Upload this read test together with the drive's SMART data"}, nil)

	// Upload accepted: SMART is read after the test and sent with it.
	h = newHarness(t).root().interactive("y\n")
	rawSSD(h, 16*MiB)
	h.sys.data["disk0"] = nvmeData(t)
	h.expect(t, h.run("test", "disk0", "-samples", "2", "-chunk", "1", "-seq", "0"), 0, []string{"● stored"}, nil)
	if len(h.cloud.uploads) != 1 || !bytes.Contains(h.cloud.uploads[0], []byte(`"read_test":{"mode":"samples"`)) {
		t.Errorf("upload %s", h.cloud.uploads)
	}

	h = newHarness(t).root()
	h.sys.rawErr = &os.PathError{Op: "open", Path: "/dev/rdisk0", Err: syscall.EPERM}
	h.expect(t, h.run("test", "disk0"), 1, nil, []string{"Error opening the device", "Full Disk Access"})

	h = newHarness(t).root()
	h.expect(t, h.run("test", "disk0", "-samples", "1"), 2, nil, []string{"invalid parameters"})
	h = newHarness(t).root()
	h.expect(t, h.run("test"), 2, nil, []string{"Usage: sudo smartdisk test"})
	h = newHarness(t).root()
	h.expect(t, h.run("test", "-nope"), 2, nil, nil)
	h = newHarness(t).root()
	h.expect(t, h.run("test", "disk9"), 1, nil, []string{"not found"})
	h = newHarness(t).root().interactive("q\n")
	h.expect(t, h.run("test"), 0, nil, nil)
}

func TestReadTestProgressAndInterrupt(t *testing.T) {
	h := newHarness(t).root()
	h.app.StderrTTY = true
	rawSSD(h, 8*MiB)
	h.expect(t, h.run("test", "disk0", "-samples", "2", "-chunk", "1", "-seq", "1"), 0, nil, []string{"Samples: 2/2"})
	if !strings.Contains(h.stderr.String(), "\r\033[K") {
		t.Error("no progress line")
	}
}

// ---- self-test ------------------------------------------------------------------

func withSelfTest(d *smart.Data, status int, remaining *int, log []smart.SelfTest) *smart.Data {
	c := *d
	st := &smart.SelfTestState{}
	st.SelfTest.Status.Value = status
	st.SelfTest.Status.RemainingPercent = remaining
	st.SelfTest.PollingMinutes.Short = 2
	st.SelfTest.PollingMinutes.Extended = 1200
	c.AtaSmartData = st
	c.AtaSmartSelfTestLog.Standard.Table = log
	return &c
}

func TestSelftestNative(t *testing.T) {
	cli.SelfTestPoll = 1 // poll immediately (1 ns)
	base := elementsData(t)
	passed := []smart.SelfTest{{Type: smart.Text{String: "Short offline"}, Status: smart.SelfTestStatus{String: "Completed without error", Passed: ptr(true)}, LifetimeHours: 4506}}
	failed := []smart.SelfTest{{Type: smart.Text{String: "Short offline"}, Status: smart.SelfTestStatus{String: "Completed: read failure", Passed: ptr(false)}, LifetimeHours: 4506}}

	h := newHarness(t)
	h.app.StderrTTY = true
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil), withSelfTest(base, 0xF5, ptr(50), nil), withSelfTest(base, 0, nil, passed)}
	h.expect(t, h.run("selftest", "disk1"), 0, []string{"disk1 · WDC WD120EDBZ-11B1HA0 · short self-test",
		"Expected duration       about 2 min (drive's own estimate)", "Result                  ● Completed without error", "━━ disk1"}, []string{"Self-test running:  50 % done"})
	if strings.Join(h.sys.started, ",") != "disk1:1" {
		t.Errorf("started %v", h.sys.started)
	}

	h = newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil), withSelfTest(base, 0, nil, failed)}
	h.expect(t, h.run("selftest", "disk1"), 3, []string{"● Completed: read failure"}, nil)

	h = newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil)}
	h.expect(t, h.run("selftest", "disk1", "-extended"), 0, []string{"extended self-test", "about 20 h 00 min",
		"The drive now tests itself in the background", "  smartdisk selftest -status disk1"}, nil)

	h = newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0xF3, ptr(30), passed)}
	h.expect(t, h.run("selftest", "-status", "disk1"), 0, []string{"State                   running – 30 % remaining",
		"Self-test log           Short offline      Completed without error  at 4,506 h"}, nil)

	h = newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0xF3, ptr(30), nil)}
	h.expect(t, h.run("selftest", "disk1"), 1, []string{"A self-test is already running (30 % remaining). Use -status to check it."}, nil)

	h = newHarness(t)
	h.expect(t, h.run("selftest", "disk0"), 1, nil, []string{"macOS does not let programs start self-tests on NVMe SSDs"})
	h = newHarness(t)
	h.expect(t, h.run("selftest", "-status", "disk0"), 0, []string{"Last self-test          none recorded"}, nil)
	h = newHarness(t)
	h.expect(t, h.run("selftest", "-abort", "disk1"), 1, nil, []string{"macOS offers no way to abort a self-test on internal drives."})

	h = newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil)}
	h.sys.startErr = errors.New("not permitted")
	h.expect(t, h.run("selftest", "disk1"), 1, nil, []string{"Error starting the self-test: not permitted"})

	h = newHarness(t)
	h.sys.readErr["disk1"] = errors.New("IOKit says no")
	h.sys.data["disk1"] = nil
	h.expect(t, h.run("selftest", "disk1"), 1, nil, []string{"Error: no SMART data: IOKit says no"})
	h = newHarness(t)
	h.sys.readErr["disk1"] = errors.New("IOKit says no")
	h.sys.data["disk1"] = nil
	h.expect(t, h.run("selftest", "-status", "disk1"), 1, nil, []string{"Error: no SMART data: IOKit says no"})

	// Progress read fails.
	h = newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil), {}}
	h.expect(t, h.run("selftest", "disk1"), 1, nil, []string{"Error reading the progress"})

	h = newHarness(t)
	h.expect(t, h.run("selftest"), 2, nil, []string{"Usage: smartdisk selftest"})
	h = newHarness(t)
	h.expect(t, h.run("selftest", "-nope"), 2, nil, nil)
	h = newHarness(t)
	h.expect(t, h.run("selftest", "disk9"), 1, nil, []string{"not found"})
	h = newHarness(t).interactive("q\n")
	h.expect(t, h.run("selftest"), 0, nil, nil)
}

func TestSelftestUSB(t *testing.T) {
	cli.SelfTestPoll = 1
	h := newHarness(t)
	h.expect(t, h.run("selftest", "disk12"), 1, nil, []string{"Self-tests on USB disks need root privileges:\n  sudo smartdisk selftest disk12"})

	// The emulated drive reports no running test, so the short test is
	// "finished" at the first poll; the report follows after the session.
	h = newHarness(t).root()
	h.expect(t, h.run("selftest", "disk12"), 0, []string{"disk12 · WDC WD120EDBZ-11B1HA0 · short self-test", "Result", "━━ disk12"}, nil)
	if got := h.sys.adapter.SelfTests; len(got) != 1 || got[0] != 1 {
		t.Errorf("self-tests %v", got)
	}

	h = newHarness(t).root()
	h.expect(t, h.run("selftest", "-abort", "disk12"), 0, []string{"Self-test aborted."}, nil)
	if got := h.sys.adapter.SelfTests; len(got) != 1 || got[0] != 0x7F {
		t.Errorf("self-tests %v", got)
	}

	h = newHarness(t).root()
	h.sys.adapter.Reject = func(cdb []byte) bool { return cdb[0] == 0x85 && cdb[4] == 0xD4 }
	h.expect(t, h.run("selftest", "-abort", "disk12"), 1, nil, []string{"Error: command rejected"})

	h = newHarness(t).root()
	h.sys.usbErr = errors.New("libusb not found")
	h.expect(t, h.run("selftest", "disk12"), 1, nil, []string{"Error: libusb not found"})
}

// ---- update ------------------------------------------------------------------------

func TestUpdateDevBuildAndErrors(t *testing.T) {
	h := newHarness(t)
	h.expect(t, h.run("update"), 1, nil, []string{"Error: cannot read the latest release"})
	h = newHarness(t)
	h.expect(t, h.run("update", "-x"), 2, nil, nil)
}

func TestReadTestDetails(t *testing.T) {
	// HDD with a weak spot (one sample 10× slower), a slow read and 12 errors.
	h := newHarness(t).root()
	rawSSD(h, 64*MiB)
	h.sys.disks[0].SolidState = ptr(false)
	h.step = 0 // only the simulated reads move the clock
	for off := int64(0); off < 64*MiB; off += 4 * MiB {
		h.sys.raw.slow[off] = 20 * time.Millisecond
	}
	h.sys.raw.slow[32*MiB] = 900 * time.Millisecond
	for _, mib := range []int64{0, 4, 8, 12, 16, 20, 24, 28, 40, 44, 48, 52} {
		h.sys.raw.fail[mib*MiB] = errors.New("input/output error")
	}
	// A full scan reads in 4 MiB steps, one rate per read on this small disk.
	h.expect(t, h.run("test", "disk0", "-full", "-slow", "500"), 3, []string{
		"Speed dips              1", "instead of ≈", "Slow reads              1  (> 500 ms, longest 900 ms)",
		"… and 2 more", "● BAD"}, nil)
}

func TestReadTestInterrupted(t *testing.T) {
	h := newHarness(t).root().interactive("")
	rawSSD(h, 16*MiB)
	h.expect(t, h.runCancelled("test", "disk0", "-samples", "2", "-chunk", "1"), 130,
		[]string{"Stopped – the result only covers the part read so far."}, nil)
	if strings.Contains(h.out(), "Upload") {
		t.Error("upload offered for an interrupted test")
	}
	h = newHarness(t).root()
	rawSSD(h, 16*MiB)
	h.expect(t, h.runCancelled("test", "disk0", "-full"), 130, nil, nil)
	if strings.Contains(h.out(), "Full scan ") {
		t.Error("average printed for a partial full scan")
	}
}

func TestReadTestUploadProblems(t *testing.T) {
	setup := func(input string) *harness {
		h := newHarness(t).root().interactive(input)
		rawSSD(h, 8*MiB)
		return h
	}
	args := []string{"test", "disk0", "-samples", "2", "-chunk", "1", "-seq", "0"}

	h := setup("y\n")
	h.sys.data["disk0"] = nil
	h.sys.readErr["disk0"] = errors.New("IOKit says no")
	h.expect(t, h.run(args...), 0, []string{"Not uploaded: IOKit says no"}, nil)

	h = setup("y\n")
	h.sys.data["disk0"] = nil
	h.expect(t, h.run(args...), 0, []string{"Not uploaded: no SMART data"}, nil)

	h = setup("y\n")
	h.sys.data["disk0"] = &smart.Data{SmartStatus: &smart.Status{Passed: true}}
	h.expect(t, h.run(args...), 0, []string{"Not uploaded: the drive did not report a model and serial number"}, nil)

	h = setup("y\n")
	h.cloud.status = 500
	h.expect(t, h.run(args...), 0, []string{"Upload failed: cloud: server unhappy"}, nil)

	// USB-to-NVMe bridge: no identity, so no upload question at all.
	h = setup("")
	h.sys.disks[0] = realtekDisk
	h.sys.raw = &rawDisk{Reader: bytes.NewReader(make([]byte, 8*MiB))}
	realtek := *realtekDisk
	realtek.Size = 8 * MiB
	h.sys.disks[0] = &realtek
	h.expect(t, h.run("test", "disk4", "-samples", "2", "-chunk", "1", "-seq", "0"), 0, nil, nil)
	if strings.Contains(h.out(), "Upload") {
		t.Error("upload offered without SMART identity")
	}

	// USB disk with SAT: SMART is read over USB for the upload.
	h = setup("y\n")
	el := *elementsDisk
	el.Size = 8 * MiB
	h.sys.disks[2] = &el
	h.expect(t, h.run("test", "disk12", "-samples", "2", "-chunk", "1", "-seq", "0"), 0, []string{"● stored"}, nil)
	if h.sys.sessions != 1 {
		t.Errorf("%d USB sessions", h.sys.sessions)
	}
}

func TestSelftestInterruptAndTimeout(t *testing.T) {
	cli.SelfTestPoll = 1
	base := elementsData(t)
	running := withSelfTest(base, 0xF9, ptr(90), nil)

	h := newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil)}
	h.expect(t, h.runCancelled("selftest", "disk1"), 130, []string{"Stopped – the drive finishes the self-test on its own"}, nil)

	h = newHarness(t)
	h.step = time.Minute
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil)}
	h.sys.data["disk1"] = running
	h.expect(t, h.run("selftest", "disk1"), 1, []string{"takes longer than expected"}, nil)

	h = newHarness(t).root()
	h.expect(t, h.runCancelled("selftest", "disk12"), 130, []string{"Stopped – the self-test was aborted."}, nil)
	if got := h.sys.adapter.SelfTests; len(got) != 2 || got[1] != 0x7F {
		t.Errorf("self-tests %v", got)
	}

	// USB: the running message mentions -abort.
	h = newHarness(t).root()
	sec := h.sys.adapter.Sectors["ata_smart_data"]
	b := append([]byte(nil), sec...)
	b[363] = 0xF4
	var sum byte
	for _, c := range b[:511] {
		sum += c
	}
	b[511] = -sum
	h.sys.adapter.Sectors["ata_smart_data"] = b
	h.expect(t, h.run("selftest", "disk12"), 1, []string{"Use -status to check it or -abort to stop it."}, nil)
}

func TestSelftestLogRendering(t *testing.T) {
	base := elementsData(t)
	var log []smart.SelfTest
	for i := 0; i < 7; i++ {
		e := smart.SelfTest{Type: smart.Text{String: "Short offline"}, LifetimeHours: int64(4500 - i)}
		switch i {
		case 0:
			e.Status = smart.SelfTestStatus{String: "Completed: read failure", Passed: ptr(false)}
		case 1:
			e.Status = smart.SelfTestStatus{String: "Aborted by host"}
		default:
			e.Status = smart.SelfTestStatus{String: "Completed without error", Passed: ptr(true)}
		}
		log = append(log, e)
	}
	h := newHarness(t)
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, log)}
	h.expect(t, h.run("selftest", "-status", "disk1"), 0, []string{"Completed: read failure  at 4,500 h", "Aborted by host"}, nil)
	if n := strings.Count(h.out(), "Short offline"); n != 5 {
		t.Errorf("%d log lines, want 5", n)
	}
}

func TestPickerSingleChoice(t *testing.T) {
	h := newHarness(t).root().interactive("\n1 2\n3\n")
	h.expect(t, h.run("usb"), 0, []string{"Please choose a single disk."}, nil)
}

func TestFlagParsing(t *testing.T) {
	h := newHarness(t).root()
	rawSSD(h, 8*MiB)
	h.expect(t, h.run("test", "-samples=2", "-chunk", "1", "-seq=0", "--", "disk0"), 0, []string{"2 samples × 1 MiB"}, nil)
}

func TestChownUnderSudo(t *testing.T) {
	out := filepath.Join(t.TempDir(), "r.pdf")
	h := newHarness(t).root()
	uid, gid := strconv.Itoa(os.Getuid()), strconv.Itoa(os.Getgid())
	h.app.Getenv = func(k string) string { return map[string]string{"SUDO_UID": uid, "SUDO_GID": gid}[k] }
	h.expect(t, h.run("pdf", "disk0", "-o", out), 0, nil, nil)
}

func TestUploadDuplicate(t *testing.T) {
	h := newHarness(t)
	h.cloud.duplicate = true
	h.expect(t, h.run("upload", "disk0"), 0, []string{"already stored (identical data)"}, nil)
}

func TestReadTestSectionLinesAppearLive(t *testing.T) {
	h := newHarness(t).root()
	h.app.StderrTTY = true
	rawSSD(h, 2*1024*MiB+8*MiB)
	h.expect(t, h.run("test", "disk0", "-samples", "2", "-chunk", "1", "-seq", "1"), 0, nil, nil)
	out := h.out()
	start, end, samples := strings.Index(out, "Sequential, start"), strings.Index(out, "Sequential, end"), strings.Index(out, "2 samples × 1 MiB")
	if start < 0 || end < start || samples < end || strings.Count(out, "Sequential, start") != 1 {
		t.Errorf("section lines missing or out of order:\n%s", out)
	}
}
