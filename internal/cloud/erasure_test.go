// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cloud_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/wipe"
)

func ptrB(b bool) *bool { return &b }

func cleanResult() *wipe.Result {
	return &wipe.Result{Size: 32 << 30, Written: 32 << 30, Checked: 1032 * wipe.SampleLen, Spots: 1032, Seed: 99,
		Digest: "ab12", Started: time.Date(2026, 11, 12, 18, 0, 0, 0, time.UTC), Elapsed: 90 * time.Minute}
}

func TestErasureCertificate(t *testing.T) {
	stick := &disk.Disk{ID: "disk13", Model: "Cruzer Blade", Protocol: "USB",
		USB: &disk.USB{Vendor: "SanDisk", Product: "Cruzer Blade", Serial: "4C53", VendorID: 0x0781, ProductID: 0x5567}}
	body, err := cloud.BuildErasure(cloud.ErasureInput{Disk: stick, Model: "SanDisk Cruzer Blade", Serial: "4C53", Identity: "USB",
		Result: cleanResult(), Formatted: "exFAT “Untitled”", Client: cloud.ClientInfo{Version: "v0.6.0", OS: "macOS 26", Arch: "arm64"}})
	if err != nil {
		t.Fatal(err)
	}
	if !cloud.IsErasure(body) || cloud.IsErasure([]byte(`{"schema":1}`)) || cloud.IsErasure([]byte("x")) {
		t.Error("IsErasure")
	}
	e, err := cloud.ParseErasure(body)
	if err != nil {
		t.Fatal(err)
	}
	if e.Disk.Media != cloud.MediaFlash || e.Disk.Serial != "4C53" || e.Disk.Identity != "USB" || e.Disk.USB["vendor_id"] != "0781" ||
		e.Verification.Mode != "sample" || e.Verification.Seed != 99 || e.Verification.Spots != 1032 ||
		e.StartedAt != "2026-11-12T18:00:00Z" || e.FinishedAt != "2026-11-12T19:30:00Z" || e.Result != "clean" || e.Client["version"] != "v0.6.0" {
		t.Errorf("%+v", e)
	}
	if !strings.HasPrefix(e.Notes[0], "Documented by SmartDisk") || !strings.Contains(e.Notes[1], "spare cells") {
		t.Errorf("notes %q", e.Notes)
	}
	if got := e.ResultText(); got != "Erased: all 34.4 GB overwritten with zeros; 1032 spots read back – all zeros." {
		t.Errorf("%q", got)
	}

	// A hard disk, checked in full, model from the OS.
	hdd := &disk.Disk{Model: "Elements 25A3", SolidState: ptrB(false)}
	r := cleanResult()
	r.Full = true
	body, _ = cloud.BuildErasure(cloud.ErasureInput{Disk: hdd, Identity: "OS", Result: r})
	e, _ = cloud.ParseErasure(body)
	if e.Disk.Model != "Elements 25A3" || e.Disk.Media != cloud.MediaHDD || e.Verification.Mode != "full" || e.Verification.Seed != 0 ||
		!strings.Contains(e.Notes[1], "NIST SP 800-88 “Clear”") || !strings.Contains(e.ResultText(), "every sector") {
		t.Errorf("%+v", e)
	}
	// Problems and stops.
	r = cleanResult()
	r.NotZero = 2
	body, _ = cloud.BuildErasure(cloud.ErasureInput{Disk: hdd, Result: r})
	if e, _ = cloud.ParseErasure(body); e.Result != "problems" || !strings.Contains(e.ResultText(), "2 spots not zero") {
		t.Errorf("%+v", e)
	}
	r.Interrupted = true
	body, _ = cloud.BuildErasure(cloud.ErasureInput{Disk: hdd, Result: r})
	if e, _ = cloud.ParseErasure(body); e.Result != "stopped" || !strings.HasPrefix(e.ResultText(), "Stopped") {
		t.Errorf("%+v", e)
	}
	if _, err := cloud.BuildErasure(cloud.ErasureInput{Disk: hdd}); err == nil {
		t.Error("no result accepted")
	}
	for _, bad := range []string{"x", `{"schema":1,"kind":"erasure","disk":{"model":" "}}`, `{"schema":2,"kind":"erasure","disk":{"model":"M"}}`} {
		if _, err := cloud.ParseErasure([]byte(bad)); !errors.Is(err, cloud.ErrNotACapture) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	var raw map[string]any
	_ = json.Unmarshal(body, &raw)
	if raw["kind"] != "erasure" {
		t.Errorf("kind %v", raw["kind"])
	}
}

func TestMedia(t *testing.T) {
	for _, c := range []struct {
		d    disk.Disk
		want string
	}{
		{disk.Disk{SolidState: ptrB(false)}, cloud.MediaHDD},
		{disk.Disk{SolidState: ptrB(true)}, cloud.MediaSSD},
		{disk.Disk{SolidState: ptrB(true), USB: &disk.USB{}}, cloud.MediaSSD},
		{disk.Disk{USB: &disk.USB{}}, cloud.MediaFlash},
		{disk.Disk{}, cloud.MediaUnknown},
	} {
		if got := cloud.MediaOf(&c.d); got != c.want {
			t.Errorf("%+v: %s", c.d, got)
		}
	}
}
