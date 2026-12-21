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

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/nvme"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// Capture is a saved report – the upload format – read back: the disk as
// it was described, its SMART data decoded again from the unmodified
// sectors, and the read test if one was included.
type Capture struct {
	Disk     *disk.Disk
	Data     *smart.Data
	ReadTest *ReadTest
	Captured time.Time
}

// ErrNotACapture is a file that is not a smartdisk report.
var ErrNotACapture = errors.New("not a smartdisk report file")

// ParseCapture reads a report built by BuildPayload. The SMART data is
// decoded from the raw sectors (or smartctl's original output), exactly as
// when the drive was read; db names the attributes.
func ParseCapture(b []byte, db *drivedb.DB) (*Capture, error) {
	var p payload
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotACapture, err)
	}
	if p.Schema != Schema || strings.TrimSpace(p.Disk.Model) == "" || strings.TrimSpace(p.Disk.Serial) == "" {
		return nil, ErrNotACapture
	}
	raw := make(map[string][]byte, len(p.Raw))
	for k, v := range p.Raw {
		bs, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return nil, fmt.Errorf("%w: sector %s: %w", ErrNotACapture, k, err)
		}
		raw[k] = bs
	}
	s, err := decodeCapture(raw, p.ReadErrors, p.Smartctl, db)
	if err != nil {
		return nil, err
	}
	s.Source = p.Source
	c := &Capture{Disk: captureDisk(p.Disk), Data: s, ReadTest: p.ReadTest}
	c.Captured, _ = time.Parse(time.RFC3339, p.CapturedAt)
	return c, nil
}

// ataSectors are the raw names that are not extra logs.
var ataSectors = map[string]bool{
	ata.RawIdentify: true, ata.RawSmartData: true, ata.RawThresholds: true, ata.RawSelfTestLog: true, ata.RawErrorLog: true,
}

func decodeCapture(raw map[string][]byte, failed map[string]string, smartctl json.RawMessage, db *drivedb.DB) (*smart.Data, error) {
	switch {
	case raw[ata.RawIdentify] != nil:
		sec := ata.Sectors{
			Identify: raw[ata.RawIdentify], SmartData: raw[ata.RawSmartData], Thresholds: raw[ata.RawThresholds],
			SelfTestLog: raw[ata.RawSelfTestLog], ErrorLog: raw[ata.RawErrorLog], Logs: map[string][]byte{},
			Failed: failed,
		}
		for k, v := range raw {
			if !ataSectors[k] {
				sec.Logs[k] = v
			}
		}
		return ata.Decode(sec, db)
	case raw[nvme.RawIdentify] != nil:
		return nvme.Decode(raw[nvme.RawIdentify], raw[nvme.RawHealth])
	case len(smartctl) > 0:
		var s smart.Data
		if err := json.Unmarshal(smartctl, &s); err != nil {
			return nil, fmt.Errorf("%w: smartctl data: %w", ErrNotACapture, err)
		}
		s.SmartctlJSON = smartctl
		return &s, nil
	}
	return nil, fmt.Errorf("%w: it holds no drive data", ErrNotACapture)
}

// captureDisk describes the disk as the report did; it has no device ID.
func captureDisk(pd payloadDisk) *disk.Disk {
	d := &disk.Disk{Model: pd.Model, Size: pd.CapacityBytes, BlockSize: 512}
	d.Protocol, d.Internal = strings.CutSuffix(pd.Transport, " (internal)")
	if pd.RotationRate != nil {
		ssd := *pd.RotationRate == 0
		d.SolidState = &ssd
	}
	if u := pd.USB; u != nil {
		d.USB = &disk.USB{Vendor: u["vendor"], Product: u["product"], VendorID: hex16(u["vendor_id"]), ProductID: hex16(u["product_id"])}
	}
	return d
}

func hex16(s string) uint16 {
	var v uint16
	_, _ = fmt.Sscanf(s, "%04x", &v)
	return v
}
