// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestBuildPayload(t *testing.T) {
	raw := &usbSMARTRaw{
		identify: fakeIdentify(),
		data:     fakeSmart([][]byte{attr(5, true, 100, 100, 3), attr(9, false, 98, 98, 0x3A, 0x47)}),
		thresh:   fakeSmart([][]byte{{5, 5}, {9, 0}}),
	}
	s := raw.toSmartData(loadDriveDB())
	s.Source = "test"
	d := &Disk{ID: "disk12", Protocol: "USB", Size: 12000138625024,
		USB: &USBInfo{Vendor: "Western Digital", Product: "Elements 25A3", VendorID: 0x1058, ProductID: 0x25a3}}

	body, err := buildPayload(d, s)
	if err != nil {
		t.Fatal(err)
	}
	if host, _ := os.Hostname(); host != "" && bytes.Contains(body, []byte(host)) {
		t.Fatal("payload must not contain the host name")
	}
	var p map[string]any
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatal(err)
	}
	disk := p["disk"].(map[string]any)
	if disk["serial"] != "5QG65M7F" || disk["model"] != "WDC WD120EDAZ-11F3RA0" || disk["transport"] != "USB" {
		t.Errorf("disk: %v", disk)
	}
	sum := p["summary"].(map[string]any)
	if sum["health"] != "CAUTION" || sum["power_on_hours"] != float64(18234) || sum["reallocated"] != float64(3) {
		t.Errorf("summary: %v", sum)
	}
	ident, _ := base64.StdEncoding.DecodeString(p["raw"].(map[string]any)["ata_identify"].(string))
	if !bytes.Equal(ident, raw.identify) {
		t.Error("raw identify sector must be uploaded unmodified")
	}

	if _, err := buildPayload(d, nil); err == nil || !strings.Contains(err.Error(), "SMART") {
		t.Error("missing SMART data should be rejected")
	}
}

// The expected value was produced by the Worker (driveIdFor in
// cloud/src/index.ts); both sides must always agree.
func TestDriveIDMatchesWorker(t *testing.T) {
	for _, in := range [][2]string{
		{"WDC WD120EDBZ-11B1HA0", "TESTSER1"},
		{"  wdc  wd120edbz-11b1ha0 ", "testser1"},
	} {
		if got := driveID(in[0], in[1]); got != "HD-NPFPB-VCAXQ" {
			t.Errorf("driveID(%q, %q) = %s", in[0], in[1], got)
		}
	}
	if driveID("Modell ä", "1") != "" || driveID("", "1") != "" {
		t.Error("non-ASCII or empty input must not produce a local drive ID")
	}
}
