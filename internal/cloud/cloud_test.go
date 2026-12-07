// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cloud

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

func sampleInput() PayloadInput {
	passed := true
	return PayloadInput{
		Disk: &disk.Disk{ID: "disk12", Protocol: "USB", Size: 12000105070592,
			USB: &disk.USB{Vendor: "Western Digital", Product: "Elements 25A3", VendorID: 0x1058, ProductID: 0x25a3}},
		Data: &smart.Data{
			ModelName: "WDC WD120EDBZ-11B1HA0", SerialNumber: "TESTSERIAL01", FirmwareVersion: "85.00A85",
			ModelFamily: "Western Digital Ultrastar (He10/12)", Source: "USB (ATA PASS-THROUGH)",
			Device: smart.DeviceInfo{Protocol: "ATA"}, UserCapacity: smart.Capacity{Bytes: 12000138625024},
			SmartStatus: &smart.Status{Passed: true}, Temperature: &smart.Temperature{Current: 37},
			PowerOnTime: &smart.PowerOnTime{Hours: 4505}, PowerCycleCount: ptr(int64(919)),
			AtaSmartAttributes: smart.AttrTable{Table: []smart.Attr{{ID: 5, Name: "Reallocated_Sector_Ct", Raw: smart.RawValue{Value: 0}}}},
			AtaSmartSelfTestLog: smart.SelfTestLog{Standard: smart.SelfTestTable{Table: []smart.SelfTest{{
				Type: smart.Text{String: "Short offline"}, Status: smart.SelfTestStatus{String: "Completed without error", Passed: &passed}, LifetimeHours: 4505}}}},
			DevStats: &smart.DevStats{PowerOnHours: ptr(int64(4505)), HighestTemp: ptr(int64(54))},
			Raw:      map[string][]byte{"ata_identify": {1, 2, 3}},
		},
		Client:   ClientInfo{Version: "v0.5.0", OS: "macOS 26.7.1", Arch: "arm64"},
		Captured: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC),
	}
}

func TestBuildPayload(t *testing.T) {
	in := sampleInput()
	in.ReadTest = &ReadTest{Mode: "samples", BytesRead: 4800000000, Result: "GOOD", SpeedDips: ptr(0)}
	body, err := BuildPayload(in)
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
	if p["schema"].(float64) != 1 || p["captured_at"] != "2026-11-11T09:00:00Z" || p["source"] != "USB (ATA PASS-THROUGH)" {
		t.Errorf("header fields: %v %v %v", p["schema"], p["captured_at"], p["source"])
	}
	cl := p["client"].(map[string]any)
	if cl["name"] != "smartdisk" || cl["version"] != "v0.5.0" || cl["os"] != "macOS 26.7.1" || len(cl) != 4 {
		t.Errorf("client: %v", cl)
	}
	d := p["disk"].(map[string]any)
	if d["serial"] != "TESTSERIAL01" || d["capacity_bytes"].(float64) != 12000138625024 || d["transport"] != "USB" ||
		d["usb"].(map[string]any)["vendor_id"] != "1058" || d["protocol"] != "ATA" {
		t.Errorf("disk: %v", d)
	}
	s := p["summary"].(map[string]any)
	if s["health"] != "GOOD" || s["power_on_hours"].(float64) != 4505 || s["reallocated"].(float64) != 0 ||
		s["devstat_power_on_hours"].(float64) != 4505 || s["highest_temperature_c"].(float64) != 54 ||
		s["last_self_test"].(map[string]any)["status"] != "Completed without error" {
		t.Errorf("summary: %v", s)
	}
	if _, ok := s["pending"]; ok {
		t.Error("absent attributes must be omitted, not reported as 0")
	}
	if raw, _ := base64.StdEncoding.DecodeString(p["raw"].(map[string]any)["ata_identify"].(string)); !bytes.Equal(raw, []byte{1, 2, 3}) {
		t.Error("raw sectors must be uploaded unmodified")
	}
	if rt := p["read_test"].(map[string]any); rt["mode"] != "samples" || rt["speed_dips"].(float64) != 0 {
		t.Errorf("read test: %v", rt)
	}
	again, _ := BuildPayload(in)
	if !bytes.Equal(body, again) {
		t.Error("the same input must produce the same payload")
	}
}

func TestBuildPayloadVariants(t *testing.T) {
	in := sampleInput()
	in.Disk = &disk.Disk{ID: "disk0", Protocol: "Apple Fabric", Internal: true, Size: 500e9}
	in.Data.UserCapacity.Bytes = 0
	in.Data.NvmeTotalCapacity = 500277792768
	in.Data.SmartctlJSON = []byte(`{"smartctl":{"exit_status":0}}`)
	in.Data.Farm = &smart.Farm{PowerOnHours: 4600, PowerCycles: 950, Assembled: "2023, week 48", Recording: "CMR"}
	body, err := BuildPayload(in)
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Disk     payloadDisk     `json:"disk"`
		Summary  summary         `json:"summary"`
		Smartctl json.RawMessage `json:"smartctl"`
	}
	json.Unmarshal(body, &p)
	if p.Disk.Transport != "Apple Fabric (internal)" || p.Disk.USB != nil || p.Disk.CapacityBytes != 500277792768 {
		t.Errorf("disk: %+v", p.Disk)
	}
	if *p.Summary.FarmPowerOnHours != 4600 || p.Summary.Manufactured != "2023, week 48" || p.Summary.Recording != "CMR" {
		t.Errorf("FARM summary: %+v", p.Summary)
	}
	if string(p.Smartctl) != `{"smartctl":{"exit_status":0}}` {
		t.Error("smartctl JSON must be embedded unmodified")
	}

	in.Data.SmartctlJSON = []byte("not json")
	if body, _ := BuildPayload(in); bytes.Contains(body, []byte("not json")) {
		t.Error("invalid smartctl output must be left out")
	}
	if _, err := BuildPayload(PayloadInput{Disk: in.Disk, Data: nil}); !errors.Is(err, ErrNoSMART) {
		t.Error("missing SMART data")
	}
	noSerial := sampleInput()
	noSerial.Data.SerialNumber = " "
	if _, err := BuildPayload(noSerial); !errors.Is(err, ErrNoIdentity) {
		t.Error("missing serial")
	}
}

// fakeCloud records requests and answers like the Worker.
func fakeCloud(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return New(srv.URL+"/", "smartdisk/test")
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestUpload(t *testing.T) {
	body := []byte(`{"schema":1}`)
	var gotUA, gotType string
	c := fakeCloud(t, func(w http.ResponseWriter, r *http.Request) {
		gotUA, gotType = r.Header.Get("User-Agent"), r.Header.Get("Content-Type")
		b, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"id": "HA-AAAAA-BBBBB", "drive_id": "HD-CCCCC-DDDDD", "sha256": sha(b),
			"flags": []string{"smart_hours_mismatch"}, "drive": map[string]any{"reports": 2, "first_seen": "2026-11-09T10:00:00Z"}})
	})
	r, err := c.Upload(context.Background(), body)
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != "HA-AAAAA-BBBBB" || r.Limited || r.Drive.Reports != 2 || r.Flags[0] != "smart_hours_mismatch" {
		t.Errorf("%+v", r)
	}
	if gotUA != "smartdisk/test" || gotType != "application/json" {
		t.Errorf("headers: %q %q", gotUA, gotType)
	}
}

func TestUploadErrors(t *testing.T) {
	body := []byte(`{"schema":1}`)
	cases := map[string]struct {
		status int
		reply  string
		check  func(*UploadResult, error) bool
	}{
		"checksum mismatch": {201, `{"id":"HA-A","sha256":"deadbeef"}`, func(r *UploadResult, err error) bool {
			return err != nil && strings.Contains(err.Error(), "checksum mismatch")
		}},
		"daily limit with latest": {429, `{"error":"limit","latest":{"id":"HA-OLD","drive_id":"HD-X"}}`, func(r *UploadResult, err error) bool {
			return err == nil && r.Limited && r.ID == "HA-OLD"
		}},
		"rate limit without latest": {429, `{"error":"too many uploads"}`, func(r *UploadResult, err error) bool {
			var e *APIError
			return errors.As(err, &e) && e.Status == 429 && e.Message == "too many uploads"
		}},
		"validation error": {400, `{"error":"summary.health must be GOOD"}`, func(r *UploadResult, err error) bool {
			return err != nil && err.Error() == "cloud: summary.health must be GOOD (HTTP 400)"
		}},
		"plain server error": {502, `bad gateway`, func(r *UploadResult, err error) bool {
			return err != nil && err.Error() == "cloud: HTTP 502"
		}},
		"garbage success": {200, `<html>`, func(r *UploadResult, err error) bool {
			return err != nil && strings.Contains(err.Error(), "unexpected response")
		}},
	}
	for name, c := range cases {
		cl := fakeCloud(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			io.WriteString(w, c.reply)
		})
		if r, err := cl.Upload(context.Background(), body); !c.check(r, err) {
			t.Errorf("%s: %+v %v", name, r, err)
		}
	}
}

func TestUploadCancelled(t *testing.T) {
	c := fakeCloud(t, func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body) // the server notices the client going away only after the body
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second): // never hang the test suite
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Upload(ctx, []byte("{}")); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("expected deadline exceeded, got %v", err)
	}
}

func TestLookups(t *testing.T) {
	var paths []string
	c := fakeCloud(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/reports/HA-AAAAA-BBBBB"):
			io.WriteString(w, `{"id":"HA-AAAAA-BBBBB","drive_id":"HD-X","drive":{"model":"M","serial":"S","capacity_bytes":5},
				"summary":{"health":"GOOD","power_on_hours":10},"flags":["firmware_changed"],"links":{"page":"https://p","raw":"https://r"}}`)
		case strings.HasPrefix(r.URL.Path, "/v1/drives"):
			io.WriteString(w, `{"drive_id":"HD-X","model":"M","serial":"S","count":1,"reports":[{"id":"HA-1","health":"GOOD","read_test":"GOOD"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":"report not found"}`)
		}
	})
	ctx := context.Background()
	r, err := c.GetReport(ctx, " ha-aaaaa-bbbbb ")
	if err != nil || r.Drive.Model != "M" || *r.Summary.PowerOnHours != 10 || *r.Drive.CapacityBytes != 5 || r.Links.Raw != "https://r" {
		t.Fatalf("report: %+v %v", r, err)
	}
	h, err := c.DriveByID(ctx, "hd-x")
	if err != nil || h.Count != 1 || *h.Reports[0].ReadTest != "GOOD" {
		t.Fatalf("drive: %+v %v", h, err)
	}
	if _, err := c.DriveByModelSerial(ctx, "WDC WD120EDBZ", "5QG 65"); err != nil {
		t.Fatal(err)
	}
	if paths[0] != "/v1/reports/HA-AAAAA-BBBBB" || paths[1] != "/v1/drives/HD-X" || paths[2] != "/v1/drives?model=WDC+WD120EDBZ&serial=5QG+65" {
		t.Errorf("paths: %v", paths)
	}
	if _, err := c.GetReport(ctx, "HA-NOPE"); !IsNotFound(err) {
		t.Errorf("not found: %v", err)
	}
	if IsNotFound(errors.New("x")) {
		t.Error("IsNotFound on a plain error")
	}
}

func TestDefaultsAndFlags(t *testing.T) {
	if New("", "ua").BaseURL != DefaultURL {
		t.Error("default URL")
	}
	if FlagText("smart_hours_mismatch") == "smart_hours_mismatch" || FlagText("new_flag") != "new_flag" {
		t.Error("flag texts")
	}
	if (&APIError{Status: 500}).Error() != "cloud: HTTP 500" {
		t.Error("APIError without message")
	}
}

func TestUploadErasure(t *testing.T) {
	body := []byte(`{"schema":1,"kind":"erasure"}`)
	c := fakeCloud(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/erasures" || r.Method != http.MethodPost {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		got, _ := io.ReadAll(r.Body)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"HE-AAAAA-BBBBB","url":"u","drive_id":null,"drive_url":null,"sha256":"` + sha(got) + `","duplicate":false,"result":"clean"}`))
	})
	r, err := c.UploadErasure(context.Background(), body)
	if err != nil || r.ID != "HE-AAAAA-BBBBB" || r.DriveID != "" || r.Result != "clean" {
		t.Fatalf("%v %+v", err, r)
	}
	for name, h := range map[string]http.HandlerFunc{
		"refused": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"unknown method"}`))
		},
		"garbage": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`<html>`))
		},
		"checksum": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"HE-A","sha256":"00"}`))
		},
	} {
		if _, err := fakeCloud(t, h).UploadErasure(context.Background(), body); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if _, err := New("http://127.0.0.1:1", "t").UploadErasure(context.Background(), body); err == nil {
		t.Error("no server: no error")
	}
}
