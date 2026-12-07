// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cloud

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/term"
	"github.com/hostatlas-app/smartdisk/internal/wipe"
)

// An erasure certificate documents a wipe: which drive, how it was erased
// and how the result was checked – as SmartDisk did it and read it back.
// Like a report it is one JSON file that can be saved, turned into a PDF
// and stored in the cloud.

// KindErasure marks an erasure certificate.
const KindErasure = "erasure"

// Media kinds, for what overwriting means.
const (
	MediaHDD     = "hdd"
	MediaSSD     = "ssd"
	MediaFlash   = "flash" // USB sticks and memory cards
	MediaUnknown = "unknown"
)

// Erasure is a certificate.
type Erasure struct {
	Schema       int               `json:"schema"`
	Kind         string            `json:"kind"`
	Client       map[string]string `json:"client"`
	Disk         ErasureDisk       `json:"disk"`
	Method       string            `json:"method"` // "overwrite-zeros-1"
	MethodText   string            `json:"method_text"`
	WrittenBytes int64             `json:"written_bytes"`
	WriteFails   int               `json:"write_failures"`
	Verification Verification      `json:"verification"`
	StartedAt    string            `json:"started_at"`
	FinishedAt   string            `json:"finished_at"`
	Duration     float64           `json:"duration_seconds"`
	Result       string            `json:"result"` // "clean", "problems" or "stopped"
	Formatted    string            `json:"formatted,omitempty"`
	Notes        []string          `json:"notes"`
}

// ErasureDisk identifies the drive.
type ErasureDisk struct {
	Model         string            `json:"model"`
	Serial        string            `json:"serial,omitempty"`
	Firmware      string            `json:"firmware,omitempty"`
	CapacityBytes int64             `json:"capacity_bytes"`
	Transport     string            `json:"transport,omitempty"`
	Media         string            `json:"media"`
	Identity      string            `json:"identity"` // where model and serial come from: "SMART", "USB" or "OS"
	USB           map[string]string `json:"usb,omitempty"`
}

// Verification is how the result was checked.
type Verification struct {
	Mode         string `json:"mode"` // "sample" or "full"
	Spots        int    `json:"spots"`
	CheckedBytes int64  `json:"checked_bytes"`
	NotZero      int    `json:"not_zero"`
	Unreadable   int    `json:"unreadable"`
	Seed         uint64 `json:"seed,omitempty"` // places of the random spots
	SHA256       string `json:"sha256"`         // over all bytes read back
}

// ErasureInput is what a certificate is built from.
type ErasureInput struct {
	Disk      *disk.Disk
	Model     string // from SMART when the drive reported it, else the OS
	Serial    string
	Firmware  string
	Identity  string
	Result    *wipe.Result
	Formatted string // "exFAT “Untitled”", "" if not formatted
	Client    ClientInfo
}

// Method of every wipe smartdisk does.
const (
	MethodZeros     = "overwrite-zeros-1"
	MethodZerosText = "Overwritten once with zeros, then read back"
)

// MediaOf names the media of a disk, for what overwriting achieves.
func MediaOf(d *disk.Disk) string {
	switch {
	case d.SolidState != nil && !*d.SolidState:
		return MediaHDD
	case d.SolidState != nil && *d.SolidState && d.USB == nil:
		return MediaSSD
	case d.USB != nil && d.SolidState == nil:
		return MediaFlash // sticks and card readers report no rotation
	case d.SolidState != nil:
		return MediaSSD
	}
	return MediaUnknown
}

// ErasureNotes are the statements every certificate carries for its media.
func ErasureNotes(media string) []string {
	notes := []string{
		"Documented by SmartDisk: this certificate states what SmartDisk wrote and what the drive returned when it was read back. It is not an independent guarantee.",
	}
	switch media {
	case MediaHDD:
		notes = append(notes, "For hard disks, overwriting every sector once is NIST SP 800-88 “Clear”.")
	default:
		notes = append(notes, "SSDs, USB sticks and memory cards keep spare cells their controller hides; overwriting cannot reach them. "+
			"Data there may survive – for these media this is not a NIST SP 800-88 “Purge”.")
	}
	return notes
}

// BuildErasure assembles a certificate.
func BuildErasure(in ErasureInput) ([]byte, error) {
	r := in.Result
	if r == nil {
		return nil, errors.New("no wipe result")
	}
	media := MediaOf(in.Disk)
	e := Erasure{
		Schema: Schema, Kind: KindErasure,
		Client: map[string]string{"name": "smartdisk", "version": in.Client.Version, "os": in.Client.OS, "arch": in.Client.Arch},
		Disk: ErasureDisk{Model: strings.TrimSpace(in.Model), Serial: strings.TrimSpace(in.Serial), Firmware: in.Firmware,
			CapacityBytes: r.Size, Transport: in.Disk.Protocol, Media: media, Identity: in.Identity},
		Method: MethodZeros, MethodText: MethodZerosText, WrittenBytes: r.Written, WriteFails: r.WriteFailures,
		Verification: Verification{Mode: "sample", Spots: r.Spots, CheckedBytes: r.Checked, NotZero: r.NotZero,
			Unreadable: r.Unreadable, Seed: r.Seed, SHA256: r.Digest},
		StartedAt:  r.Started.UTC().Format(time.RFC3339),
		FinishedAt: r.Started.Add(r.Elapsed).UTC().Format(time.RFC3339),
		Duration:   r.Elapsed.Seconds(),
		Result:     "clean",
		Formatted:  in.Formatted,
		Notes:      ErasureNotes(media),
	}
	if r.Full {
		e.Verification.Mode, e.Verification.Seed = "full", 0
	}
	switch {
	case r.Interrupted:
		e.Result = "stopped"
	case !r.Clean():
		e.Result = "problems"
	}
	if e.Disk.Model == "" {
		e.Disk.Model = in.Disk.Model
	}
	if u := in.Disk.USB; u != nil {
		e.Disk.USB = map[string]string{"vendor_id": fmt.Sprintf("%04x", u.VendorID), "product_id": fmt.Sprintf("%04x", u.ProductID),
			"vendor": u.Vendor, "product": u.Product}
	}
	return json.Marshal(e)
}

// IsErasure tells a certificate from a report.
func IsErasure(b []byte) bool {
	var k struct {
		Kind string `json:"kind"`
	}
	return json.Unmarshal(b, &k) == nil && k.Kind == KindErasure
}

// ParseErasure reads a certificate.
func ParseErasure(b []byte) (*Erasure, error) {
	var e Erasure
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotACapture, err)
	}
	if e.Schema != Schema || e.Kind != KindErasure || strings.TrimSpace(e.Disk.Model) == "" {
		return nil, ErrNotACapture
	}
	return &e, nil
}

// ResultText is the certificate's verdict in a sentence.
func (e *Erasure) ResultText() string {
	switch e.Result {
	case "clean":
		what := fmt.Sprintf("%d spots", e.Verification.Spots)
		if e.Verification.Mode == "full" {
			what = "every sector"
		}
		return fmt.Sprintf("Erased: all %s overwritten with zeros; %s read back – all zeros.", term.Bytes(float64(e.WrittenBytes)), what)
	case "stopped":
		return "Stopped before the end – the drive was not completely erased."
	}
	return fmt.Sprintf("Problems: %d write failures, %d spots not zero, %d unreadable – the drive may not be completely erased.",
		e.WriteFails, e.Verification.NotZero, e.Verification.Unreadable)
}
