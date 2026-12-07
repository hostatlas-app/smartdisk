// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/api"
)

// savedReport writes disk1's capture from `info --json` to a file, as the
// app's "Export JSON" does.
func savedReport(t *testing.T) (path string, body []byte) {
	t.Helper()
	h := newHarness(t)
	if code := h.run("info", "--json", "disk1", "disk12"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var l api.ReportList
	if err := json.Unmarshal(h.stdout.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	if l.Reports[0].Capture == "" || l.Reports[1].Capture != "" {
		t.Fatalf("capture only for reports with SMART identity: %q / %q", l.Reports[0].Capture[:20], l.Reports[1].Capture)
	}
	path = filepath.Join(t.TempDir(), "WDC report.json")
	body = []byte(l.Reports[0].Capture)
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, body
}

func TestPDFFromASavedReport(t *testing.T) {
	path, body := savedReport(t)
	out := filepath.Join(t.TempDir(), "r.pdf")
	h := newHarness(t)
	h.sys.disks = nil // no disk is read
	h.expect(t, h.run("pdf", "-from", path, "-o", out, "-cloud"), 0, []string{"PDF saved: " + out}, []string{"stored as HA-TEST1-00000"})
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"WDC WD120EDBZ-11B1HA0", "Cloud report ID\\(s\\): HA-TEST1-00000", "1 disk\\(s\\)"} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("PDF lacks %q", want)
		}
	}
	if bytes.Contains(b, []byte("disk1 \\267")) {
		t.Error("a saved report has no device ID")
	}
	if len(h.cloud.uploads) != 1 || !bytes.Equal(h.cloud.uploads[0], body) {
		t.Error("-cloud must upload the file byte for byte")
	}
}

func TestPDFFromRejects(t *testing.T) {
	path, _ := savedReport(t)
	other := filepath.Join(t.TempDir(), "other.json")
	_ = os.WriteFile(other, []byte(`{"schema":1}`), 0o600)
	big := filepath.Join(t.TempDir(), "big.json")
	_ = os.WriteFile(big, bytes.Repeat([]byte(" "), 4<<20+1), 0o600)
	for _, c := range []struct {
		args []string
		code int
		err  string
	}{
		{[]string{"pdf", "-from", path, "disk0"}, 2, "Usage: smartdisk pdf"},
		{[]string{"pdf", "-from", path, "-usb"}, 2, "Usage: smartdisk pdf"},
		{[]string{"pdf", "-from", "/nonexistent.json"}, 1, "no such file"},
		{[]string{"pdf", "-from", other}, 1, "not a smartdisk report file"},
		{[]string{"pdf", "-from", big}, 1, "larger than 4 MB"},
		{[]string{"upload", "-from", path, "disk0"}, 2, "Usage: smartdisk upload"},
		{[]string{"upload", "-from", other}, 1, "not a smartdisk report file"},
	} {
		h := newHarness(t)
		h.expect(t, h.run(c.args...), c.code, nil, []string{c.err})
	}
}

func TestUploadASavedReport(t *testing.T) {
	path, body := savedReport(t)
	h := newHarness(t).interactive("y\n")
	h.expect(t, h.run("upload", "-from", path), 0, []string{
		"• WDC WD120EDBZ-11B1HA0  serial", "Upload? [y/N]", "WDC WD120EDBZ-11B1HA0 ━", "● stored", "HA-TEST1-00000",
	}, nil)
	if len(h.cloud.uploads) != 1 || !bytes.Equal(h.cloud.uploads[0], body) {
		t.Error("not uploaded byte for byte")
	}
	h = newHarness(t).interactive("n\n")
	h.expect(t, h.run("upload", "-from", path), 0, []string{"Nothing uploaded."}, nil)
	if len(h.cloud.uploads) != 0 {
		t.Error("uploaded after no")
	}
}

func TestJSONUploadOfASavedReport(t *testing.T) {
	path, body := savedReport(t)
	decode := func(h *harness) api.Upload {
		var u api.Upload
		if err := json.Unmarshal(h.stdout.Bytes(), &u); err != nil {
			t.Fatalf("%v: %s", err, h.stdout.String())
		}
		return u
	}
	h := newHarness(t)
	if code := h.run("upload", "--json", "-from", path); code != 0 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	u := decode(h)
	if u.ID != "HA-TEST1-00000" || u.State != "stored" || u.DriveID != "HD-TEST0-00000" || u.Reports != 1 ||
		len(u.Flags) != 1 || !strings.Contains(u.Warnings[0], "capacity") || !bytes.Equal(h.cloud.uploads[0], body) {
		t.Errorf("%+v", u)
	}
	h = newHarness(t)
	h.cloud.duplicate = true
	h.run("upload", "--json", "-from", path)
	if u := decode(h); u.State != "duplicate" {
		t.Errorf("duplicate: %+v", u)
	}
	h = newHarness(t)
	h.cloud.status = http.StatusTooManyRequests
	h.run("upload", "--json", "-from", path)
	if u := decode(h); u.State != "limited" {
		t.Errorf("limited: %+v", u)
	}
	for _, c := range []struct {
		mod  func(h *harness)
		args []string
		code int
		err  string
	}{
		{nil, []string{"upload", "--json"}, 2, "usage: smartdisk upload --json -from"},
		{nil, []string{"upload", "--json", "-from", path, "disk0"}, 2, "usage"},
		{nil, []string{"upload", "--json", "-from", "/nonexistent.json"}, 1, "no such file"},
		{func(h *harness) { h.cloud.status = 500 }, []string{"upload", "--json", "-from", path}, 1, "server unhappy"},
	} {
		h := newHarness(t)
		if c.mod != nil {
			c.mod(h)
		}
		code := h.run(c.args...)
		var e struct{ Error string }
		_ = json.Unmarshal(h.stdout.Bytes(), &e)
		if code != c.code || !strings.Contains(e.Error, c.err) {
			t.Errorf("%v: exit %d, %q", c.args, code, h.stdout.String())
		}
	}
}
