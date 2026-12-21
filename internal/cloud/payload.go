// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cloud

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// Schema is the report format version understood by the cloud.
const Schema = 1

// ClientInfo identifies the uploading program – and nothing about the computer
// except the OS version and architecture.
type ClientInfo struct {
	Version string // e.g. "v0.5.0"
	OS      string // e.g. "macOS 26.7.1 (25G241)"
	Arch    string // e.g. "arm64"
}

// ReadTest is the summary of a surface read test as stored in the cloud.
type ReadTest struct {
	Mode            string  `json:"mode"` // "samples" or "full"
	BytesRead       int64   `json:"bytes_read"`
	DiskBytes       int64   `json:"disk_bytes"`
	Samples         int     `json:"samples,omitempty"`
	SampleMiB       int     `json:"sample_mib,omitempty"`
	ReadErrors      int     `json:"read_errors"`
	SlowReads       int     `json:"slow_reads"`
	SlowThresholdMs int     `json:"slow_threshold_ms"`
	SpeedDips       *int    `json:"speed_dips,omitempty"` // not evaluated on SSDs
	AvgMBps         float64 `json:"avg_mb_s"`
	MinMBps         float64 `json:"min_mb_s"`
	MaxMBps         float64 `json:"max_mb_s"`
	LongestReadMs   int64   `json:"longest_read_ms"`
	DurationS       int64   `json:"duration_s"`
	Result          string  `json:"result"` // GOOD, CAUTION, BAD
	Verdict         string  `json:"verdict"`
}

// PayloadInput is everything an upload is built from.
type PayloadInput struct {
	Disk     *disk.Disk
	Data     *smart.Data
	ReadTest *ReadTest // optional
	Client   ClientInfo
	Captured time.Time
}

type payload struct {
	Schema     int               `json:"schema"`
	Client     map[string]string `json:"client"`
	CapturedAt string            `json:"captured_at"`
	Source     string            `json:"source"`
	Disk       payloadDisk       `json:"disk"`
	Summary    summary           `json:"summary"`
	Attributes []smart.Attr      `json:"attributes,omitempty"`
	NVMe       *smart.NvmeHealth `json:"nvme,omitempty"`
	DevStats   *smart.DevStats   `json:"device_statistics,omitempty"`
	Farm       *smart.Farm       `json:"seagate_farm,omitempty"`
	ReadTest   *ReadTest         `json:"read_test,omitempty"`
	Raw        map[string]string `json:"raw,omitempty"` // base64 of the unmodified sectors
	// ReadErrors says, by raw-sector name, why an optional log could not be read.
	ReadErrors map[string]string `json:"read_errors,omitempty"`
	Smartctl   json.RawMessage   `json:"smartctl,omitempty"` // smartctl's original output
}

type payloadDisk struct {
	Model         string            `json:"model"`
	Serial        string            `json:"serial"`
	Firmware      string            `json:"firmware,omitempty"`
	Family        string            `json:"family,omitempty"`
	CapacityBytes int64             `json:"capacity_bytes,omitempty"`
	Protocol      string            `json:"protocol,omitempty"`
	Transport     string            `json:"transport,omitempty"`
	RotationRate  *int              `json:"rotation_rate,omitempty"`
	USB           map[string]string `json:"usb,omitempty"`
}

type summary struct {
	Health              string    `json:"health"`
	Reasons             []string  `json:"reasons,omitempty"`
	Notes               []string  `json:"notes,omitempty"`
	PowerOnHours        *int64    `json:"power_on_hours,omitempty"`
	PowerCycles         *int64    `json:"power_cycles,omitempty"`
	TemperatureC        *int      `json:"temperature_c,omitempty"`
	LifePercent         *int      `json:"life_percent,omitempty"`
	Reallocated         *int64    `json:"reallocated,omitempty"`
	Pending             *int64    `json:"pending,omitempty"`
	Uncorrectable       *int64    `json:"uncorrectable,omitempty"`
	MediaErrors         *int64    `json:"media_errors,omitempty"`
	BytesRead           *int64    `json:"bytes_read,omitempty"`
	BytesWritten        *int64    `json:"bytes_written,omitempty"`
	DevstatPowerOnHours *int64    `json:"devstat_power_on_hours,omitempty"`
	FarmPowerOnHours    *int64    `json:"farm_power_on_hours,omitempty"`
	FarmPowerCycles     *int64    `json:"farm_power_cycles,omitempty"`
	Recording           string    `json:"recording,omitempty"`
	Manufactured        string    `json:"manufactured,omitempty"`
	HighestTemperatureC *int64    `json:"highest_temperature_c,omitempty"`
	LastSelfTest        *selfTest `json:"last_self_test,omitempty"`
}

type selfTest struct {
	Type          string `json:"type"`
	Status        string `json:"status"`
	Passed        *bool  `json:"passed,omitempty"`
	LifetimeHours int64  `json:"lifetime_hours"`
}

func ptr[T any](v T) *T { return &v }

// Errors returned by BuildPayload.
var (
	ErrNoSMART    = errors.New("no SMART data – USB disks need `-usb` (with sudo)")
	ErrNoIdentity = errors.New("the drive did not report a model and serial number")
)

// BuildPayload assembles an upload. It deliberately contains no host name,
// user name or file information – only the drive, its SMART data (including
// the unmodified sectors) and the client's version, OS version and architecture.
func BuildPayload(in PayloadInput) ([]byte, error) {
	d, s := in.Disk, in.Data
	if !s.HasSMART() {
		return nil, ErrNoSMART
	}
	if strings.TrimSpace(s.SerialNumber) == "" || strings.TrimSpace(s.ModelName) == "" {
		return nil, ErrNoIdentity
	}
	h := health.Evaluate(s)
	p := payload{
		Schema:     Schema,
		Client:     map[string]string{"name": "smartdisk", "version": in.Client.Version, "os": in.Client.OS, "arch": in.Client.Arch},
		CapturedAt: in.Captured.UTC().Format(time.RFC3339),
		Source:     s.Source,
		Disk: payloadDisk{
			Model: s.ModelName, Serial: s.SerialNumber, Firmware: s.FirmwareVersion, Family: s.ModelFamily,
			CapacityBytes: d.Size, Protocol: s.Device.Protocol, Transport: d.Protocol, RotationRate: s.RotationRate,
		},
		Summary: summary{
			Health: h.Level.String(), Reasons: h.Reasons, Notes: h.Hints, Recording: health.Recording(s),
			PowerCycles: s.PowerCycleCount,
		},
		Attributes: s.AtaSmartAttributes.Table,
		NVMe:       s.NvmeLog,
		DevStats:   s.DevStats,
		Farm:       s.Farm,
		ReadTest:   in.ReadTest,
	}
	if s.UserCapacity.Bytes > 0 {
		p.Disk.CapacityBytes = s.UserCapacity.Bytes
	} else if s.NvmeTotalCapacity > 0 {
		p.Disk.CapacityBytes = s.NvmeTotalCapacity
	}
	if d.Internal {
		p.Disk.Transport += " (internal)"
	}
	if u := d.USB; u != nil {
		p.Disk.USB = map[string]string{
			"vendor_id": fmt.Sprintf("%04x", u.VendorID), "product_id": fmt.Sprintf("%04x", u.ProductID),
			"vendor": u.Vendor, "product": u.Product,
		}
	}
	fillSummary(&p.Summary, s, h)
	if len(s.Raw) > 0 {
		p.Raw = make(map[string]string, len(s.Raw))
		for k, v := range s.Raw {
			p.Raw[k] = base64.StdEncoding.EncodeToString(v)
		}
	}
	if len(s.SmartctlJSON) > 0 && json.Valid(s.SmartctlJSON) {
		p.Smartctl = s.SmartctlJSON
	}
	p.ReadErrors = s.ReadErrors
	return json.Marshal(p)
}

func fillSummary(sum *summary, s *smart.Data, h health.Result) {
	if s.PowerOnTime != nil {
		sum.PowerOnHours = ptr(s.PowerOnTime.Hours)
	}
	if s.Temperature != nil {
		sum.TemperatureC = ptr(s.Temperature.Current)
	}
	if h.LifePercent >= 0 {
		sum.LifePercent = ptr(h.LifePercent)
	}
	for id, dst := range map[int]**int64{5: &sum.Reallocated, 197: &sum.Pending, 198: &sum.Uncorrectable} {
		if a := s.Attr(id); a != nil {
			*dst = ptr(a.Raw.Value)
		}
	}
	if n := s.NvmeLog; n != nil {
		sum.MediaErrors = ptr(n.MediaErrors)
	}
	if v := s.BytesRead(); v >= 0 {
		sum.BytesRead = ptr(v)
	}
	if v := s.BytesWritten(); v >= 0 {
		sum.BytesWritten = ptr(v)
	}
	if ds := s.DevStats; ds != nil {
		sum.DevstatPowerOnHours = ds.PowerOnHours
		sum.HighestTemperatureC = ds.HighestTemp
	}
	if f := s.Farm; f != nil {
		sum.FarmPowerOnHours = ptr(f.PowerOnHours)
		sum.FarmPowerCycles = ptr(f.PowerCycles)
		sum.Manufactured = f.Assembled
	}
	if tests := s.SelfTests(); len(tests) > 0 {
		t := tests[0]
		sum.LastSelfTest = &selfTest{Type: t.Type.String, Status: t.Status.String, Passed: t.Status.Passed, LifetimeHours: t.LifetimeHours}
	}
}
