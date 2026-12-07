// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/cloud"
)

func TestWipeAStick(t *testing.T) {
	h := stickHarness(t, 8*MiB)
	for i := range h.sys.stick.data {
		h.sys.stick.data[i] = 0xAB
	}
	dir := t.TempDir()
	pdfPath, certPath := filepath.Join(dir, "c.pdf"), filepath.Join(dir, "c.json")
	code := h.run("wipe", "disk12", "-confirm", "disk12", "-o", pdfPath, "-save", certPath)
	h.expect(t, code, 0, []string{
		"Erase disk12", "Everything on disk12 is lost.", "spare cells overwriting cannot reach",
		"Erasure certificate · Western Digital Elements 25A3", "35514736354D3746  (from USB)",
		"Overwritten once with zeros, then read back", "● CLEAN", "Documented by SmartDisk",
		`formatted as exFAT “Untitled”`, "Certificate saved: " + certPath, "PDF saved: " + pdfPath,
	}, []string{"Unmounting disk12", "Overwriting disk12", "Formatting disk12 as exFAT"})
	if !bytes.Equal(h.sys.stick.data, make([]byte, 8*MiB)) {
		t.Error("not overwritten with zeros")
	}
	if strings.Join(h.sys.formats, ",") != "disk12 0" {
		t.Errorf("formats %v", h.sys.formats)
	}
	b, _ := os.ReadFile(certPath)
	e, err := cloud.ParseErasure(b)
	if err != nil || e.Result != "clean" || e.Disk.Identity != "USB" {
		t.Fatalf("%v %+v", err, e)
	}
	if p, _ := os.ReadFile(pdfPath); !bytes.Contains(p, []byte("Erasure Certificate")) {
		t.Error("PDF")
	}

	// The saved certificate becomes a PDF again, also with its cloud ID.
	h = newHarness(t)
	out := filepath.Join(dir, "again.pdf")
	h.expect(t, h.run("pdf", "-from", certPath, "-o", out), 0, []string{"PDF saved: " + out}, nil)
	h = newHarness(t)
	h.expect(t, h.run("pdf", "-from", certPath, "-cloud", "-o", out), 0, []string{"PDF saved"}, []string{"stored as HE-TEST1-00000"})
	if p, _ := os.ReadFile(out); !bytes.Contains(p, []byte("Cloud certificate ID: HE-TEST1-00000")) {
		t.Error("PDF lacks the certificate ID")
	}
	if len(h.cloud.uploads) != 1 || !bytes.Equal(h.cloud.uploads[0], b) {
		t.Error("the certificate must be uploaded byte for byte")
	}
	h = newHarness(t)
	h.cloud.status = 500
	h.expect(t, h.run("pdf", "-from", certPath, "-cloud", "-o", out), 1, nil, []string{"server unhappy"})
}

func TestUploadACertificate(t *testing.T) {
	h := stickHarness(t, 8*MiB)
	cert := filepath.Join(t.TempDir(), "c.json")
	h.run("wipe", "disk12", "-confirm", "disk12", "-save", cert)
	body, _ := os.ReadFile(cert)

	h = newHarness(t).interactive("y\n")
	h.expect(t, h.run("upload", "-from", cert), 0, []string{
		"This erasure certificate will be stored permanently", "35514736354D3746  (CLEAN", "Upload? [y/N]",
		"Erasure certificate · Western Digital Elements 25A3", "● stored", "HE-TEST1-00000", "HD-TEST0-00000",
	}, nil)
	if len(h.cloud.uploads) != 1 || !bytes.Equal(h.cloud.uploads[0], body) {
		t.Error("not uploaded byte for byte")
	}
	h = newHarness(t).interactive("n\n")
	h.expect(t, h.run("upload", "-from", cert), 0, []string{"Nothing uploaded."}, nil)
	h = newHarness(t)
	h.cloud.duplicate = true
	h.expect(t, h.run("upload", "-from", cert, "-y"), 0, []string{"already stored (identical certificate)"}, nil)
	h = newHarness(t)
	h.cloud.status = 500
	h.expect(t, h.run("upload", "-from", cert, "-y"), 1, nil, []string{"server unhappy"})

	h = newHarness(t)
	h.expect(t, h.run("upload", "--json", "-from", cert), 0, []string{`"kind": "erasure"`, `"id": "HE-TEST1-00000"`, `"state": "stored"`}, nil)
	h = newHarness(t)
	h.cloud.duplicate = true
	h.expect(t, h.run("upload", "--json", "-from", cert), 0, []string{`"state": "duplicate"`}, nil)
	h = newHarness(t)
	h.cloud.status = 500
	h.expect(t, h.run("upload", "--json", "-from", cert), 1, []string{"server unhappy"}, nil)
}

func TestWipeIdentityAndVerification(t *testing.T) {
	// SMART identity when the drive reports it; full check; no format.
	h := stickHarness(t, 8*MiB)
	h.sys.data["disk12"] = elementsData(t)
	delete(h.sys.readErr, "disk12")
	h.expect(t, h.run("wipe", "disk12", "-confirm", "disk12", "-verify", "full", "-no-format"), 0,
		[]string{"(from SMART)", "every sector read back"}, nil)
	if len(h.sys.formats) != 0 {
		t.Error("formatted with -no-format")
	}
	// Neither SMART nor a USB serial: the OS model, no serial.
	h = stickHarness(t, 8*MiB)
	h.sys.disks[2].USB.Serial = ""
	h.expect(t, h.run("wipe", "disk12", "-confirm", "disk12"), 0, []string{"not reported  (from OS)"}, nil)
}

func TestWipeProblemsAndStops(t *testing.T) {
	// A counterfeit stick reads back zeros everywhere: the wipe is clean –
	// finding the fake is the capacity test's job.
	h := stickHarness(t, 3*MiB)
	h.expect(t, h.run("wipe", "disk12", "-confirm", "disk12"), 0, []string{"CLEAN"}, nil)

	// A stick that acknowledges writes but keeps its data.
	h = stickHarness(t, 8*MiB)
	h.sys.stick.data[0] = 1
	h.sys.stick.ignore = true
	h.expect(t, h.run("wipe", "disk12", "-confirm", "disk12"), 3, []string{"● PROBLEMS", "1 spots not zero"}, nil)

	h = stickHarness(t, 8*MiB)
	h.sys.formatErr = errors.New("busy")
	h.expect(t, h.run("wipe", "disk12", "-confirm", "disk12"), 0, nil, []string{"Formatting failed – busy"})

	h = stickHarness(t, 8*MiB)
	h.expect(t, h.runCancelled("wipe", "disk12", "-confirm", "disk12"), 130, []string{"STOPPED"}, nil)

	h = stickHarness(t, 8*MiB).interactive("disk12\n")
	h.expect(t, h.run("wipe", "disk12"), 0, []string{"Type disk12 to erase it:", "CLEAN"}, nil)
	h = stickHarness(t, 8*MiB).interactive("x\n")
	h.expect(t, h.run("wipe", "disk12"), 0, []string{"Nothing was changed."}, nil)
}

func TestWipeRefusals(t *testing.T) {
	for _, c := range []struct {
		mod  func(h *harness)
		args []string
		code int
		err  string
	}{
		{nil, []string{"wipe"}, 2, "Usage: sudo smartdisk wipe"},
		{nil, []string{"wipe", "disk12", "-verify", "most"}, 2, "Usage: sudo smartdisk wipe"},
		{nil, []string{"wipe", "disk12", "-x"}, 2, "Usage: sudo smartdisk wipe"},
		{func(h *harness) { h.app.Euid = 501 }, nil, 1, "sudo smartdisk wipe disk12"},
		{nil, []string{"wipe", "disk9", "-confirm", "disk9"}, 1, "disk disk9 not found"},
		{nil, []string{"wipe", "disk0", "-confirm", "disk0"}, 1, "internal disk"},
		{nil, []string{"wipe", "disk12"}, 1, "erasing destroys everything on disk12 – confirm it with -confirm disk12"},
		{func(h *harness) { bootDisk(h) }, nil, 1, "starts a Mac"},
		{func(h *harness) { h.sys.unmountErr = errors.New("busy") }, nil, 1, "could not be unmounted"},
		{func(h *harness) { h.sys.rwErr = syscall.EPERM }, nil, 1, "Full Disk Access"},
		{nil, []string{"wipe", "disk12", "-confirm", "disk12", "-save", "/nonexistent/dir/c.json"}, 1, "no such file"},
		{nil, []string{"wipe", "disk12", "-confirm", "disk12", "-o", "/nonexistent/dir/c.pdf"}, 1, "no such file"},
	} {
		h := stickHarness(t, 8*MiB)
		if c.mod != nil {
			c.mod(h)
		}
		args := c.args
		if args == nil {
			args = []string{"wipe", "disk12", "-confirm", "disk12"}
		}
		h.expect(t, h.run(args...), c.code, nil, []string{c.err})
	}
}

func TestJSONWipe(t *testing.T) {
	h := stickHarness(t, 8*MiB)
	if code := h.run("wipe", "--json", "disk12", "-confirm", "disk12"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	ev := events(t, h)
	var phases []string
	var final float64
	for _, e := range ev {
		if e.Type == "progress" {
			if len(phases) == 0 || phases[len(phases)-1] != e.Phase {
				phases = append(phases, e.Phase)
			}
			final = e.Percent
			if len(e.Map) != 320 {
				t.Errorf("map %d", len(e.Map))
			}
		}
	}
	w := last(t, ev).Wipe
	if strings.Join(phases, ",") != "write,verify" || final != 100 || w == nil || w.Result != "clean" || !w.Formatted ||
		w.Media != "flash" || !cloud.IsErasure([]byte(w.Certificate)) || !strings.HasPrefix(w.ResultText, "Erased") {
		t.Fatalf("phases %v, final %v, %+v", phases, final, w)
	}
	h = stickHarness(t, 8*MiB)
	h.sys.formatErr = errors.New("busy")
	h.run("wipe", "--json", "disk12", "-confirm", "disk12", "-verify", "full")
	if w := last(t, events(t, h)).Wipe; w == nil || w.FormatError != "busy" || w.Formatted {
		t.Errorf("%+v", w)
	}
	for _, c := range []struct {
		mod  func(h *harness)
		args []string
		code int
		err  string
	}{
		{nil, []string{"wipe", "--json"}, 2, "usage: smartdisk wipe --json"},
		{nil, []string{"wipe", "--json", "disk12", "-verify", "x"}, 2, "usage"},
		{nil, []string{"wipe", "--json", "disk9", "-confirm", "disk9"}, 1, "disk9"},
		{func(h *harness) { h.app.Euid = 501 }, nil, 1, "administrator rights"},
		{nil, []string{"wipe", "--json", "disk12"}, 1, "-confirm disk12"},
		{func(h *harness) { h.sys.unmountErr = errors.New("busy") }, nil, 1, "could not be unmounted"},
	} {
		h := stickHarness(t, 8*MiB)
		if c.mod != nil {
			c.mod(h)
		}
		args := c.args
		if args == nil {
			args = []string{"wipe", "--json", "disk12", "-confirm", "disk12"}
		}
		code := h.run(args...)
		if e := last(t, events(t, h)); code != c.code || e.Type != "error" || !strings.Contains(e.Error, c.err) {
			t.Errorf("%v: exit %d, %+v", args, code, e)
		}
	}
}
