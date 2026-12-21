// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cloud_test

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/nvme"
	"github.com/hostatlas-app/smartdisk/internal/sat/sattest"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

var captured = time.Date(2026, 11, 12, 15, 0, 0, 0, time.UTC)

// roundTrip saves a report and reads it back.
func roundTrip(t *testing.T, d *disk.Disk, s *smart.Data, rt *cloud.ReadTest) *cloud.Capture {
	t.Helper()
	body, err := cloud.BuildPayload(cloud.PayloadInput{Disk: d, Data: s, ReadTest: rt, Captured: captured,
		Client: cloud.ClientInfo{Version: "v0.5.0", OS: "macOS 26", Arch: "arm64"}})
	if err != nil {
		t.Fatal(err)
	}
	c, err := cloud.ParseCapture(body, drivedb.New(""))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCaptureOfAnATADrive(t *testing.T) {
	raw := sattest.ElementsSectors(t)
	sec := ata.Sectors{Identify: raw[ata.RawIdentify], SmartData: raw[ata.RawSmartData], Thresholds: raw[ata.RawThresholds],
		SelfTestLog: raw[ata.RawSelfTestLog], ErrorLog: raw[ata.RawErrorLog], Logs: map[string][]byte{}}
	for k, v := range raw {
		if strings.HasPrefix(k, "ata_devstat") || strings.HasPrefix(k, "seagate") {
			sec.Logs[k] = v
		}
	}
	s, err := ata.Decode(sec, drivedb.New(""))
	if err != nil {
		t.Fatal(err)
	}
	s.Source = "USB (ATA PASS-THROUGH)"
	d := &disk.Disk{ID: "disk12", Model: "Elements 25A3", Protocol: "USB", Size: 12000105070592, BlockSize: 512,
		USB: &disk.USB{Vendor: "Western Digital", Product: "Elements 25A3", VendorID: 0x1058, ProductID: 0x25a3}}
	rt := &cloud.ReadTest{Mode: "full", Result: "GOOD"}
	c := roundTrip(t, d, s, rt)

	got := c.Data
	if s.DevStats == nil || len(s.Raw) < 6 {
		t.Fatalf("the recording should carry device statistics: %d raw sectors", len(s.Raw))
	}
	if got.ModelName != s.ModelName || got.SerialNumber != s.SerialNumber || got.Source != s.Source ||
		!reflect.DeepEqual(got.AtaSmartAttributes, s.AtaSmartAttributes) || !reflect.DeepEqual(got.DevStats, s.DevStats) ||
		!reflect.DeepEqual(got.AtaSmartSelfTestLog, s.AtaSmartSelfTestLog) || !reflect.DeepEqual(got.Raw, s.Raw) {
		t.Errorf("decoded again differently:\n%+v\n%+v", got, s)
	}
	if c.Disk.ID != "" || c.Disk.Protocol != "USB" || c.Disk.Internal || c.Disk.Size != s.UserCapacity.Bytes ||
		*c.Disk.SolidState || c.Disk.USB.VendorID != 0x1058 || c.Disk.USB.ProductID != 0x25a3 || c.Disk.USB.Vendor != "Western Digital" {
		t.Errorf("disk %+v %+v", c.Disk, c.Disk.USB)
	}
	if c.ReadTest == nil || c.ReadTest.Mode != "full" || !c.Captured.Equal(captured) {
		t.Errorf("read test %+v, captured %v", c.ReadTest, c.Captured)
	}
}

// A drive that returned no error log: the saved report keeps why, so
// opening it again explains the missing log the same way.
func TestCaptureKeepsReadErrors(t *testing.T) {
	raw := sattest.ElementsSectors(t)
	sec := ata.Sectors{Identify: raw[ata.RawIdentify], SmartData: raw[ata.RawSmartData], Thresholds: raw[ata.RawThresholds],
		Logs: map[string][]byte{}}
	sec.Fail(ata.RawErrorLog, "sat: ATA command aborted")
	sec.Fail(ata.RawExtErrorLog, "not in the drive's log directory")
	s, err := ata.Decode(sec, drivedb.New(""))
	if err != nil {
		t.Fatal(err)
	}
	want := "SMART READ LOG 0x01: sat: ATA command aborted; READ LOG EXT 0x03: not in the drive's log directory"
	if s.ErrorLogProblem != want {
		t.Fatalf("problem %q", s.ErrorLogProblem)
	}
	d := &disk.Disk{ID: "disk12", Model: "Elements 25A3", Protocol: "USB", Size: 12000105070592, BlockSize: 512}
	c := roundTrip(t, d, s, nil)
	if c.Data.ErrorLogProblem != want || !reflect.DeepEqual(c.Data.ReadErrors, s.ReadErrors) {
		t.Errorf("after reading back: %q %v", c.Data.ErrorLogProblem, c.Data.ReadErrors)
	}
}

func TestCaptureOfAnNVMeDrive(t *testing.T) {
	s, err := nvme.Decode(sattest.NVMeBuffers())
	if err != nil {
		t.Fatal(err)
	}
	s.Source = "macOS IOKit"
	d := &disk.Disk{ID: "disk0", Model: "TEST NVME SSD 1TB", Protocol: "Apple Fabric", Size: 1000204886016, Internal: true}
	c := roundTrip(t, d, s, nil)
	if c.Data.ModelName != "TEST NVME SSD 1TB" || !reflect.DeepEqual(c.Data.NvmeLog, s.NvmeLog) ||
		c.Disk.Protocol != "Apple Fabric" || !c.Disk.Internal || !*c.Disk.SolidState || c.Disk.USB != nil || c.ReadTest != nil {
		t.Errorf("%+v %+v", c.Data, c.Disk)
	}
}

func TestCaptureFromSmartctl(t *testing.T) {
	b, err := os.ReadFile("../smart/testdata/smartctl-nvme.json")
	if err != nil {
		t.Fatal(err)
	}
	var s smart.Data
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	s.SmartctlJSON, s.Source = b, "smartctl"
	c := roundTrip(t, &disk.Disk{ID: "disk0", Protocol: "PCI-Express"}, &s, nil)
	if c.Data.ModelName != s.ModelName || c.Data.SerialNumber != s.SerialNumber || len(c.Data.SmartctlJSON) == 0 || c.Data.Source != "smartctl" {
		t.Errorf("%+v", c.Data)
	}
}

func TestCaptureRejectsOtherFiles(t *testing.T) {
	db := drivedb.New("")
	for name, body := range map[string]string{
		"not JSON":     `PDF-1.4`,
		"other schema": `{"schema":2,"disk":{"model":"M","serial":"S"}}`,
		"no identity":  `{"schema":1,"disk":{"model":"M","serial":" "}}`,
		"bad sector":   `{"schema":1,"disk":{"model":"M","serial":"S"},"raw":{"ata_identify":"%%%"}}`,
		"no data":      `{"schema":1,"disk":{"model":"M","serial":"S"}}`,
		"bad smartctl": `{"schema":1,"disk":{"model":"M","serial":"S"},"smartctl":[1]}`,
		"bad identify": `{"schema":1,"disk":{"model":"M","serial":"S"},"raw":{"ata_identify":"AAAA"}}`,
		"short nvme":   `{"schema":1,"disk":{"model":"M","serial":"S"},"raw":{"nvme_identify":"AAAA"}}`,
	} {
		if _, err := cloud.ParseCapture([]byte(body), db); err == nil {
			t.Errorf("%s: accepted", name)
		} else if name != "bad identify" && name != "short nvme" && !errors.Is(err, cloud.ErrNotACapture) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
