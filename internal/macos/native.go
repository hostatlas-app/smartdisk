// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

import (
	"context"
	"errors"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/nvme"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// ErrNoNativeSMART means IOKit has no SMART-capable driver for the disk
// (e.g. every USB disk).
var ErrNoNativeSMART = errors.New("no SMART-capable driver for this disk")

// NativeResult is what the IOKit SMART user clients returned.
type NativeResult struct {
	NVMe                       bool
	NVMeIdentify, NVMeHealth   []byte
	ATA                        ata.Sectors
	DevStats                   []byte // SMART READ LOG 0x04, pages 0..7 in one buffer
	StatusValid, StatusFailing bool   // SMART RETURN STATUS
}

// SourceIOKit is smart.Data.Source for native reads.
const SourceIOKit = "macOS IOKit"

// DecodeNative turns a native read into smart.Data.
func DecodeNative(r NativeResult, db *drivedb.DB) (*smart.Data, error) {
	var d *smart.Data
	var err error
	if r.NVMe {
		d, err = nvme.Decode(r.NVMeIdentify, r.NVMeHealth)
	} else {
		s := r.ATA
		if len(r.DevStats) > 0 {
			if s.Logs == nil {
				s.Logs = map[string][]byte{}
			}
			ata.SplitSMARTDevStats(r.DevStats, s.Logs)
		}
		d, err = ata.Decode(s, db)
		// The drive's own verdict beats the threshold comparison.
		if err == nil && r.StatusValid {
			d.SmartStatus = &smart.Status{Passed: !r.StatusFailing}
		}
	}
	if err != nil {
		return nil, err
	}
	d.Source = SourceIOKit
	return d, nil
}

// Reader reads SMART data natively, with smartctl as an optional fallback.
type Reader struct {
	Native   func(bsd string) (NativeResult, error) // IOKit (nil off macOS)
	Smartctl Smartctl
	DB       *drivedb.DB
}

// Read reads SMART data natively through IOKit; smartctl is only used when it
// is installed and the native path did not work. The native error is kept
// when the fallback has nothing better.
func (r Reader) Read(ctx context.Context, bsd string) (*smart.Data, error) {
	nativeErr := ErrNoNativeSMART
	if r.Native != nil {
		res, err := r.Native(bsd)
		if err == nil {
			return DecodeNative(res, r.DB)
		}
		nativeErr = err
	}
	if r.Smartctl.Path == "" {
		return nil, nativeErr
	}
	if d, err := r.Smartctl.Read(ctx, bsd); d.HasSMART() {
		return d, err
	}
	return nil, nativeErr
}
