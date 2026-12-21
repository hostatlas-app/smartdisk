// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package api is smartdisk's machine-readable interface: the JSON written by
// `--json` and read by the macOS app. It is a stable, versioned contract –
// fields are only ever added; renaming or removing one needs a new Schema.
//
// Short commands (list, info) print one document. Long-running ones (usb,
// test, selftest) print newline-delimited Events, ending with "result" or
// "error".
package api

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"

	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/driveid"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/readtest"
	"github.com/hostatlas-app/smartdisk/internal/rescue"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// Schema is the version of this format.
const Schema = 1

// Disk is a physical disk as the operating system sees it.
type Disk struct {
	ID            string `json:"id"`
	Model         string `json:"model"`
	Protocol      string `json:"protocol"`
	OSSmartStatus string `json:"os_smart_status,omitempty"` // "Verified", "Failing", "Not Supported"
	SizeBytes     int64  `json:"size_bytes"`
	BlockSize     int64  `json:"block_size"`
	Internal      bool   `json:"internal"`
	Kind          string `json:"kind"` // "ssd", "hdd" or "unknown"
	USB           *USB   `json:"usb,omitempty"`
	// The volumes a person would recognize, and whether the disk starts a
	// Mac or holds Time Machine backups (erasing asks twice then). Only in
	// `list`.
	Volumes     []Volume `json:"volumes,omitempty"`
	Bootable    bool     `json:"bootable,omitempty"`
	TimeMachine bool     `json:"time_machine,omitempty"`
}

// Volume is a volume on a disk.
type Volume struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	MountPoint string `json:"mount_point,omitempty"`
	Bytes      int64  `json:"bytes,omitempty"`
	System     bool   `json:"system,omitempty"`
	Backup     bool   `json:"backup,omitempty"`
}

// USB describes the adapter of a USB disk.
type USB struct {
	Vendor    string `json:"vendor,omitempty"`
	Product   string `json:"product,omitempty"`
	VendorID  string `json:"vendor_id"`  // "1058"
	ProductID string `json:"product_id"` // "25a3"
	Speed     string `json:"speed"`      // "USB 3 (5 Gbit/s)"
	// SMARTOverUSB is true when smartdisk can read SMART through the adapter
	// (needs administrator rights); Unsupported says why not.
	SMARTOverUSB bool   `json:"smart_over_usb"`
	Unsupported  string `json:"unsupported,omitempty"`
}

// NewDisk converts a disk; usbNote is sat.Unsupported for its adapter.
func NewDisk(d *disk.Disk, usbNote string) Disk {
	out := Disk{
		ID: d.ID, Model: d.Model, Protocol: d.Protocol, OSSmartStatus: d.SMARTStatus,
		SizeBytes: d.Size, BlockSize: d.BlockSize, Internal: d.Internal, Kind: "unknown",
	}
	if d.SolidState != nil {
		out.Kind = map[bool]string{true: "ssd", false: "hdd"}[*d.SolidState]
	}
	if u := d.USB; u != nil {
		out.USB = &USB{
			Vendor: u.Vendor, Product: u.Product, Speed: u.SpeedString(),
			VendorID: fmt.Sprintf("%04x", u.VendorID), ProductID: fmt.Sprintf("%04x", u.ProductID),
			SMARTOverUSB: usbNote == "", Unsupported: usbNote,
		}
	}
	return out
}

// Health is the rating.
type Health struct {
	Level       string   `json:"level"` // GOOD, CAUTION, BAD, UNKNOWN
	Reasons     []string `json:"reasons"`
	Notes       []string `json:"notes"`
	LifePercent *int     `json:"life_percent,omitempty"` // remaining SSD life
}

// HourSource is one independent power-on hour record.
type HourSource struct {
	Name  string `json:"name"`
	Hours int64  `json:"hours"`
}

// CrossCheck compares SMART's power-on hours with the drive's own logs.
type CrossCheck struct {
	Consistent bool         `json:"consistent"`
	Sources    []HourSource `json:"sources"`
}

// Values are the key figures of a report; absent ones are omitted.
type Values struct {
	PowerOnHours        *int64 `json:"power_on_hours,omitempty"`
	PowerCycles         *int64 `json:"power_cycles,omitempty"`
	Usage               string `json:"usage,omitempty"` // "≈ 4.8 h per power-on – …"
	TemperatureC        *int   `json:"temperature_c,omitempty"`
	HighestTemperatureC *int64 `json:"highest_temperature_c,omitempty"`
	LowestTemperatureC  *int64 `json:"lowest_temperature_c,omitempty"`
	RatedMaxTempC       *int64 `json:"rated_max_temperature_c,omitempty"`
	Reallocated         *int64 `json:"reallocated,omitempty"`
	Pending             *int64 `json:"pending,omitempty"`
	Uncorrectable       *int64 `json:"uncorrectable,omitempty"`
	CRCErrors           *int64 `json:"crc_errors,omitempty"`
	// ReportedUncorrectable is the device statistics' count of errors the
	// drive reported as uncorrectable (ATA, General Errors).
	ReportedUncorrectable *int64      `json:"reported_uncorrectable,omitempty"`
	MediaErrors           *int64      `json:"media_errors,omitempty"`
	AvailableSpare        *int        `json:"available_spare,omitempty"`
	BytesRead             *int64      `json:"bytes_read,omitempty"`
	BytesWritten          *int64      `json:"bytes_written,omitempty"`
	Recording             string      `json:"recording,omitempty"` // "SMR" or "CMR"
	Manufactured          string      `json:"manufactured,omitempty"`
	CrossCheck            *CrossCheck `json:"cross_check,omitempty"`
	SelfTestRemaining     *int        `json:"self_test_remaining_percent,omitempty"` // a self-test is running
}

// Attr is one ATA SMART attribute.
type Attr struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Value      int    `json:"value"`
	Worst      int    `json:"worst"`
	Thresh     int    `json:"thresh"`
	Raw        int64  `json:"raw"`
	RawText    string `json:"raw_text"`
	Prefailure bool   `json:"prefailure"`
	Critical   bool   `json:"critical"`              // one of the attributes that rate a drive CAUTION when non-zero
	WhenFailed string `json:"when_failed,omitempty"` // "now" or "past"
}

// SelfTest is one self-test log entry, newest first.
type SelfTest struct {
	Type          string `json:"type"`
	Status        string `json:"status"`
	Passed        *bool  `json:"passed,omitempty"`
	LifetimeHours int64  `json:"lifetime_hours"`
}

// ErrorLog is what the drive recorded about commands that failed.
type ErrorLog struct {
	// Count is the drive's error count since manufacture; Entries are the
	// ones it still holds, newest first (the summary log keeps five). Count
	// 0 without entries: the drive returned an empty log.
	Count   int        `json:"count"`
	Log     string     `json:"log"` // "extended" (0x03), "summary" (0x01) or "none"
	Entries []ATAError `json:"entries"`
	// Unavailable says why the drive returned no error log (Log "none"):
	// "SMART READ LOG 0x01: …; READ LOG EXT 0x03: …".
	Unavailable string `json:"unavailable,omitempty"`
}

// ATAError is one logged error: the registers the failing command ended
// with and the commands before it (oldest first, the failing one last).
type ATAError struct {
	Number         int             `json:"number"`
	LifetimeHours  int64           `json:"lifetime_hours"`
	Description    string          `json:"description"` // "Error: UNC at LBA = 0x… = …"
	ErrorRegister  int             `json:"error_register"`
	StatusRegister int             `json:"status_register"`
	LBA            int64           `json:"lba"`
	Count          int             `json:"count"`
	Commands       []LoggedCommand `json:"commands"`
}

// LoggedCommand is a command in an error log entry.
type LoggedCommand struct {
	Name                string `json:"name"` // "READ FPDMA QUEUED"
	Command             int    `json:"command"`
	Features            int    `json:"features"`
	Count               int    `json:"count"`
	LBA                 int64  `json:"lba"`
	PowerupMilliseconds int64  `json:"powerup_milliseconds"`
}

// NewErrorLog converts the drive's error log; nil when the drive returned
// none. An empty log (count 0, no entries) is reported: the drive has
// logged no failed command.
func NewErrorLog(s *smart.Data) *ErrorLog {
	count, entries := s.ErrorLogCount(), s.ErrorLogEntries()
	if count == 0 && len(entries) == 0 && !s.ErrorLogRead() {
		if s == nil || s.ErrorLogProblem == "" {
			return nil
		}
		return &ErrorLog{Log: "none", Entries: []ATAError{}, Unavailable: s.ErrorLogProblem}
	}
	l := &ErrorLog{Count: count, Log: "summary", Entries: []ATAError{}}
	ext := s.AtaSmartErrorLog.Extended
	if len(ext.Table) > 0 || (len(entries) == 0 && (ext.Count > 0 || (count == 0 && ext.Read()))) {
		l.Log = "extended"
	}
	for _, e := range entries {
		r := e.CompletionRegisters
		a := ATAError{
			Number: e.ErrorNumber, LifetimeHours: e.LifetimeHours, Description: e.ErrorDescription,
			ErrorRegister: r.Error, StatusRegister: r.Status, LBA: r.LBA, Count: r.Count, Commands: []LoggedCommand{},
		}
		for _, c := range e.PreviousCommands {
			a.Commands = append(a.Commands, LoggedCommand{
				Name: c.CommandName, Command: c.Registers.Command, Features: c.Registers.Features,
				Count: c.Registers.Count, LBA: c.Registers.LBA, PowerupMilliseconds: c.PowerupMilliseconds,
			})
		}
		l.Entries = append(l.Entries, a)
	}
	return l
}

// Report is everything known about one disk.
type Report struct {
	Schema        int        `json:"schema"`
	Disk          Disk       `json:"disk"`
	HasSMART      bool       `json:"has_smart"`
	Error         string     `json:"error,omitempty"` // why SMART could not be read
	Model         string     `json:"model,omitempty"`
	Serial        string     `json:"serial,omitempty"`
	Firmware      string     `json:"firmware,omitempty"`
	Family        string     `json:"family,omitempty"`
	DriveID       string     `json:"drive_id,omitempty"` // HD-… (cloud drive ID)
	CapacityBytes int64      `json:"capacity_bytes,omitempty"`
	Source        string     `json:"source,omitempty"`
	Drive         *Drive     `json:"drive,omitempty"` // hardware details from IDENTIFY
	Health        Health     `json:"health"`
	Values        Values     `json:"values"`
	Attributes    []Attr     `json:"attributes"`
	SelfTests     []SelfTest `json:"self_tests"`
	// ErrorLog is the drive's ATA error log; absent when it logged no error
	// or the log could not be read.
	ErrorLog *ErrorLog `json:"error_log,omitempty"`
	// Capture is the complete report file – the cloud upload format with the
	// unmodified sectors – as a string, so it can be saved byte for byte and
	// handed to `pdf -from` or `upload -from`. Empty without SMART identity.
	Capture string `json:"capture,omitempty"`
}

// Drive is what the drive says about its hardware and features.
type Drive struct {
	RotationRPM      *int      `json:"rotation_rpm,omitempty"` // 0 = solid state
	FormFactor       string    `json:"form_factor,omitempty"`  // 3.5"
	Interface        string    `json:"interface,omitempty"`    // "SATA 3.2"
	LinkMax          string    `json:"link_max,omitempty"`     // "6.0 Gb/s"
	LinkCurrent      string    `json:"link_current,omitempty"`
	Standard         string    `json:"standard,omitempty"` // "ACS-2"
	LogicalBlockSize int       `json:"logical_block_size,omitempty"`
	Features         []Feature `json:"features"`
}

// Feature is an optional ATA feature the drive supports; Enabled is omitted
// when the drive does not report whether it is on.
type Feature struct {
	Name    string `json:"name"`
	Enabled *bool  `json:"enabled,omitempty"`
}

// NewDrive collects the hardware details, or returns nil when there are none.
func NewDrive(s *smart.Data) *Drive {
	if s == nil {
		return nil
	}
	d := &Drive{
		RotationRPM: s.RotationRate, FormFactor: s.FormFactor.Name, Interface: s.SataVersion.String,
		LinkMax: s.InterfaceSpeed.Max.String, LinkCurrent: s.InterfaceSpeed.Current.String,
		Standard: s.AtaVersion.String, LogicalBlockSize: s.LogicalBlockSize, Features: []Feature{},
	}
	if d.Interface == "" && s.Device.Protocol == "NVMe" {
		d.Interface = "NVMe"
	}
	for _, f := range s.Features {
		d.Features = append(d.Features, Feature{Name: f.Name, Enabled: f.Enabled})
	}
	if d.RotationRPM == nil && d.FormFactor == "" && d.Interface == "" && d.Standard == "" && len(d.Features) == 0 {
		return nil
	}
	return d
}

func ptr[T any](v T) *T { return &v }

// NewReport builds the report of a disk (s may be nil when SMART could not be read).
func NewReport(d *disk.Disk, s *smart.Data, readErr error, usbNote string) Report {
	r := Report{
		Schema: Schema, Disk: NewDisk(d, usbNote), HasSMART: s.HasSMART(),
		Health: Health{Reasons: []string{}, Notes: []string{}}, Attributes: []Attr{}, SelfTests: []SelfTest{},
	}
	if readErr != nil {
		r.Error = readErr.Error()
	}
	h := health.Evaluate(s)
	r.Health.Level = h.Level.String()
	r.Health.Reasons = append(r.Health.Reasons, h.Reasons...)
	r.Health.Notes = append(r.Health.Notes, h.Hints...)
	if h.LifePercent >= 0 {
		r.Health.LifePercent = ptr(h.LifePercent)
	}
	if s == nil {
		return r
	}
	r.Model, r.Serial, r.Firmware, r.Family, r.Source = s.ModelName, s.SerialNumber, s.FirmwareVersion, s.ModelFamily, s.Source
	if r.Model != "" && r.Serial != "" {
		r.DriveID = driveid.ID(r.Model, r.Serial)
	}
	r.CapacityBytes = s.UserCapacity.Bytes
	if r.CapacityBytes == 0 {
		r.CapacityBytes = s.NvmeTotalCapacity
	}
	r.Values = values(s)
	r.Drive = NewDrive(s)
	for _, a := range s.AtaSmartAttributes.Table {
		_, critical := health.CriticalAttrs[a.ID]
		r.Attributes = append(r.Attributes, Attr{
			ID: a.ID, Name: a.Name, Value: a.Value, Worst: a.Worst, Thresh: a.Thresh,
			Raw: a.Raw.Value, RawText: a.Raw.String, Prefailure: a.Flags.Prefailure, Critical: critical, WhenFailed: a.WhenFailed,
		})
	}
	for _, t := range s.SelfTests() {
		r.SelfTests = append(r.SelfTests, SelfTest{Type: t.Type.String, Status: t.Status.String, Passed: t.Status.Passed, LifetimeHours: t.LifetimeHours})
	}
	r.ErrorLog = NewErrorLog(s)
	return r
}

func values(s *smart.Data) Values {
	var v Values
	if s.PowerOnTime != nil {
		v.PowerOnHours = ptr(s.PowerOnTime.Hours)
	}
	v.PowerCycles = s.PowerCycleCount
	if s.PowerCycleCount != nil {
		v.Usage = health.UsageProfile(health.RealHours(s), health.RealCycles(s))
	}
	if s.Temperature != nil {
		v.TemperatureC = ptr(s.Temperature.Current)
	}
	if ds := s.DevStats; ds != nil {
		v.HighestTemperatureC, v.LowestTemperatureC, v.RatedMaxTempC = ds.HighestTemp, ds.LowestTemp, ds.MaxOperatingTemp
		v.ReportedUncorrectable = ds.ReportedUncorrectable
	}
	for id, dst := range map[int]**int64{5: &v.Reallocated, 197: &v.Pending, 198: &v.Uncorrectable, 199: &v.CRCErrors} {
		if a := s.Attr(id); a != nil {
			*dst = ptr(a.Raw.Value)
		}
	}
	if n := s.NvmeLog; n != nil {
		v.MediaErrors = ptr(n.MediaErrors)
		v.AvailableSpare = ptr(n.AvailableSpare)
	}
	if b := s.BytesRead(); b >= 0 {
		v.BytesRead = ptr(b)
	}
	if b := s.BytesWritten(); b >= 0 {
		v.BytesWritten = ptr(b)
	}
	v.Recording = health.Recording(s)
	if s.Farm != nil {
		v.Manufactured = s.Farm.Assembled
	}
	if src := health.HourSources(s); len(src) >= 2 && src[0].Name == "SMART" {
		cc := &CrossCheck{Consistent: true}
		for i, x := range src {
			cc.Sources = append(cc.Sources, HourSource{x.Name, x.Hours})
			if i > 0 && health.HoursMismatch(src[0].Hours, x.Hours) {
				cc.Consistent = false
			}
		}
		v.CrossCheck = cc
	}
	if rem, ok := s.SelfTestRunning(); ok {
		v.SelfTestRemaining = ptr(rem)
	}
	return v
}

// DiskList is the output of `smartdisk list --json`.
type DiskList struct {
	Schema int    `json:"schema"`
	Disks  []Disk `json:"disks"`
}

// ReportList is the output of `smartdisk info --json`.
type ReportList struct {
	Schema  int      `json:"schema"`
	Reports []Report `json:"reports"`
}

// Bench is the result of `smartdisk bench`.
type Bench struct {
	Tests       []BenchTest `json:"tests"`
	Interrupted bool        `json:"interrupted"`
	// The write tests' file: its volume and size, or why they did not run.
	WriteVolume  string `json:"write_volume,omitempty"`
	WriteBytes   int64  `json:"write_bytes,omitempty"`
	WriteSkipped string `json:"write_skipped,omitempty"`
	// Connection is set when the USB connection, not the drive, sets the speed.
	Connection string `json:"connection,omitempty"`
}

// BenchTest is one measurement: "seq-read", "rand-read", "seq-write", "rand-write".
type BenchTest struct {
	Test           string  `json:"test"`
	Title          string  `json:"title"`
	BytesPerSecond float64 `json:"bytes_per_second"`
	IOPS           float64 `json:"iops"`
	AvgLatencyMs   float64 `json:"avg_latency_ms"`
	MaxLatencyMs   float64 `json:"max_latency_ms"`
	Bytes          int64   `json:"bytes"`
	Seconds        float64 `json:"seconds"`
	Error          string  `json:"error,omitempty"`
}

// Inspection is the result of `smartdisk inspect`: advice on a used drive.
type Inspection struct {
	Advice      string            `json:"advice"` // "recommended", "caution", "avoid", "unknown"
	Text        string            `json:"text"`
	Checks      []InspectionCheck `json:"checks"`
	Interrupted bool              `json:"interrupted"`
	// Report is the SMART report; its capture includes the read test, so
	// uploading it stores both.
	Report   *Report   `json:"report,omitempty"`
	ReadTest *ReadTest `json:"read_test,omitempty"`
	// CloudDriveURL is the drive's page in the SmartDisk Cloud, when it has reports there.
	CloudDriveURL string `json:"cloud_drive_url,omitempty"`
	CloudReports  int    `json:"cloud_reports"`
}

// InspectionCheck is one line of an inspection.
type InspectionCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "ok", "warn", "bad", "skipped"
	Text   string `json:"text"`
}

// ReadTest is the result of a read test.
type ReadTest struct {
	Mode            string    `json:"mode"` // "samples" or "full"
	Interrupted     bool      `json:"interrupted"`
	BytesRead       int64     `json:"bytes_read"`
	DiskBytes       int64     `json:"disk_bytes"`
	DurationSeconds float64   `json:"duration_seconds"`
	AvgBytesPerSec  float64   `json:"avg_bytes_per_second"`
	ReadErrors      []Offset  `json:"read_errors"`
	SlowReads       []int64   `json:"slow_reads"` // offsets
	SlowThresholdMs int64     `json:"slow_threshold_ms"`
	LongestReadMs   int64     `json:"longest_read_ms"`
	Sections        []Section `json:"sections"`
	Rates           []Rate    `json:"rates"` // per sample, or per 1 % in a full scan
	Dips            []Rate    `json:"speed_dips"`
	DipsEvaluated   bool      `json:"speed_dips_evaluated"` // false on SSDs
	Level           string    `json:"level"`
	Verdict         string    `json:"verdict"`
}

// Offset is a failed read.
type Offset struct {
	Offset int64  `json:"offset"`
	Bytes  int64  `json:"bytes,omitempty"` // length of the failed read
	Error  string `json:"error"`
}

// Section is a timed sequential stretch.
type Section struct {
	Label          string  `json:"label"`
	Bytes          int64   `json:"bytes"`
	BytesPerSecond float64 `json:"bytes_per_second"`
}

// Rate is a read speed at a disk offset.
type Rate struct {
	Offset         int64   `json:"offset"`
	BytesPerSecond float64 `json:"bytes_per_second"`
	Expected       float64 `json:"expected_bytes_per_second,omitempty"` // dips: the neighbors' mean
}

// Rescue is the result of a rescue run (`smartdisk rescue`).
type Rescue struct {
	Image           string  `json:"image"`
	Map             string  `json:"map"`
	Resumed         bool    `json:"resumed"` // continued an earlier rescue
	DiskBytes       int64   `json:"disk_bytes"`
	RescuedBytes    int64   `json:"rescued_bytes"`
	BadBytes        int64   `json:"bad_bytes"`
	PendingBytes    int64   `json:"pending_bytes"` // not tried yet (interrupted)
	BadAreas        []Area  `json:"bad_areas"`     // at most MaxBadAreas
	BadAreasTotal   int     `json:"bad_areas_total"`
	ReadErrors      int     `json:"read_errors"` // in this run
	DurationSeconds float64 `json:"duration_seconds"`
	Interrupted     bool    `json:"interrupted"`
	Complete        bool    `json:"complete"`
	Level           string  `json:"level"`
	Verdict         string  `json:"verdict"`
}

// Area is a stretch of a disk.
type Area struct {
	Offset int64 `json:"offset"`
	Bytes  int64 `json:"bytes"`
}

// MaxBadAreas limits the bad areas listed in a Rescue.
const MaxBadAreas = 1000

// Repair is the result of `smartdisk repair`.
type Repair struct {
	CheckedBytes int64        `json:"checked_bytes"`
	TotalBytes   int64        `json:"total_bytes"`
	Repaired     int          `json:"repaired"`   // rewritten, and readable now
	Unrepaired   int          `json:"unrepaired"` // still unreadable after the write
	Weak         int          `json:"weak"`       // failed once, then read – left alone
	Spots        []RepairSpot `json:"spots"`      // at most MaxBadAreas
	SpotsTotal   int          `json:"spots_total"`
	// The drive's counters before and after, when SMART can be read.
	PendingBefore     *int64  `json:"pending_before,omitempty"`
	PendingAfter      *int64  `json:"pending_after,omitempty"`
	ReallocatedBefore *int64  `json:"reallocated_before,omitempty"`
	ReallocatedAfter  *int64  `json:"reallocated_after,omitempty"`
	DurationSeconds   float64 `json:"duration_seconds"`
	Interrupted       bool    `json:"interrupted"`
	Level             string  `json:"level"`
	Verdict           string  `json:"verdict"`
	Error             string  `json:"error,omitempty"` // why it stopped early (not set when interrupted)
}

// RepairSpot is one place that could not be read.
type RepairSpot struct {
	Offset  int64  `json:"offset"`
	Bytes   int64  `json:"bytes"`
	Outcome string `json:"outcome"`         // "repaired", "unrepaired" or "weak"
	Zeroed  int    `json:"zeroed_sectors"`  // sectors that became zeros
	Error   string `json:"error,omitempty"` // the write failed
}

// Capacity is the result of `smartdisk capacity`: how much a disk really
// stores, as SmartDisk read it back.
type Capacity struct {
	SizeBytes        int64   `json:"size_bytes"`        // what the disk reports
	GoodBytes        int64   `json:"good_bytes"`        // written and read back correctly
	UsableBytes      int64   `json:"usable_bytes"`      // usable without losing data (whole MiB)
	OverwrittenBytes int64   `json:"overwritten_bytes"` // held another sector's data: writes wrapped around
	LostBytes        int64   `json:"lost_bytes"`
	UncheckedBytes   int64   `json:"unchecked_bytes"` // not read back when stopped
	FirstBad         *int64  `json:"first_bad,omitempty"`
	WrapBytes        int64   `json:"wrap_bytes,omitempty"` // writes came back after this many bytes
	WriteFailures    int     `json:"write_failures"`
	DurationSeconds  float64 `json:"duration_seconds"`
	Interrupted      bool    `json:"interrupted"`
	Formatted        bool    `json:"formatted"`
	FormatError      string  `json:"format_error,omitempty"`
	Map              string  `json:"map"` // MapCells cells: '+' correct, '-' problem, '~' written, '?' not written
	Level            string  `json:"level"`
	Verdict          string  `json:"verdict"`
}

// Wipe is the result of `smartdisk wipe`.
type Wipe struct {
	// Certificate is the erasure certificate as a string, byte for byte –
	// for `pdf -from` and `upload -from`.
	Certificate string `json:"certificate"`
	Result      string `json:"result"` // "clean", "problems" or "stopped"
	ResultText  string `json:"result_text"`
	Media       string `json:"media"` // hdd, ssd, flash, unknown
	Formatted   bool   `json:"formatted"`
	FormatError string `json:"format_error,omitempty"`
	Map         string `json:"map"`
}

// Format is the result of `smartdisk format`.
type Format struct {
	FileSystem string `json:"file_system"` // exfat, apfs, hfs, fat32
	Label      string `json:"label"`       // "Mac OS Extended (Journaled)"
	Name       string `json:"name"`
	Scheme     string `json:"scheme"` // GPT or MBR
}

// Upload is the result of `smartdisk upload --json`.
type Upload struct {
	Schema    int      `json:"schema"`
	Kind      string   `json:"kind"` // "report" or "erasure"
	ID        string   `json:"id"`
	URL       string   `json:"url"`
	DriveID   string   `json:"drive_id,omitempty"`
	DriveURL  string   `json:"drive_url,omitempty"`
	SHA256    string   `json:"sha256"`
	State     string   `json:"state"` // "stored", "duplicate" or "limited" (the drive's latest report)
	Reports   int      `json:"drive_reports"`
	FirstSeen string   `json:"drive_first_seen,omitempty"`
	Flags     []string `json:"flags"`
	Warnings  []string `json:"warnings"` // the flags explained
}

// MapCells is the length of a rescue progress event's map.
const MapCells = 320

// NewRescue converts a rescue result.
func NewRescue(res *rescue.Result, image, mapPath string, resumed bool, level health.Level, verdict string) *Rescue {
	r := &Rescue{
		Image: image, Map: mapPath, Resumed: resumed, DiskBytes: res.Size, RescuedBytes: res.Rescued,
		BadBytes: res.Bad, PendingBytes: res.Pending, BadAreas: []Area{}, BadAreasTotal: len(res.BadAreas),
		ReadErrors: res.Errors, DurationSeconds: res.Elapsed.Seconds(), Interrupted: res.Interrupted,
		Complete: res.Complete(), Level: level.String(), Verdict: verdict,
	}
	for i, a := range res.BadAreas {
		if i == MaxBadAreas {
			break
		}
		r.BadAreas = append(r.BadAreas, Area{a.Pos, a.Size})
	}
	return r
}

// Event is one line of a long-running command's output.
type Event struct {
	Type string `json:"type"` // "step", "progress", "result", "error"

	// step: a human-readable stage ("Ejecting disk12 …"); each new step ends the previous one.
	Message string `json:"message,omitempty"`

	// progress
	// read test: "sequential", "samples", "full"; self-test: "selftest".
	// inspect also sends it with its steps: "surface", "smart", "selftest", "history".
	Phase          string  `json:"phase,omitempty"`
	Label          string  `json:"label,omitempty"`
	Done           int64   `json:"done,omitempty"`
	Total          int64   `json:"total,omitempty"`
	BytesPerSecond float64 `json:"bytes_per_second,omitempty"`
	Sample         int     `json:"sample,omitempty"`
	Samples        int     `json:"samples,omitempty"`
	Percent        float64 `json:"percent,omitempty"`
	ETASeconds     float64 `json:"eta_seconds,omitempty"`
	ReadErrors     int     `json:"read_errors,omitempty"`
	SlowReads      int     `json:"slow_reads,omitempty"`
	BadBytes       int64   `json:"bad_bytes,omitempty"` // rescue: unreadable so far
	// rescue and capacity: the disk in MapCells equal stretches, one character each –
	// '+' rescued, '~' partly rescued, '?' not read yet, '*' damaged and
	// still to be read sector by sector, '-' holds an unreadable sector –
	// and the byte the last read reached.
	Map      string `json:"map,omitempty"`
	Position int64  `json:"position,omitempty"`
	// repair: places rewritten so far, and those still unreadable.
	Repaired   int `json:"repaired,omitempty"`
	Unrepaired int `json:"unrepaired,omitempty"`

	// result
	Report   *Report   `json:"report,omitempty"`
	ReadTest *ReadTest `json:"read_test,omitempty"`
	Rescue   *Rescue   `json:"rescue,omitempty"`
	Repair   *Repair   `json:"repair,omitempty"`
	Capacity *Capacity `json:"capacity,omitempty"`
	Format   *Format   `json:"format,omitempty"`
	Wipe     *Wipe     `json:"wipe,omitempty"`
	// inspect: the used-drive check
	Inspection *Inspection `json:"inspection,omitempty"`
	Bench      *Bench      `json:"bench,omitempty"`

	// error
	Error string `json:"error,omitempty"`
}

// Stream writes Events as newline-delimited JSON. It is safe for concurrent use.
type Stream struct {
	mu sync.Mutex
	w  io.Writer
}

// NewStream returns a stream writing to w.
func NewStream(w io.Writer) *Stream { return &Stream{w: w} }

// Emit writes one event.
func (s *Stream) Emit(e Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := json.Marshal(e)
	if err != nil { // only possible with NaN/Inf rates; drop them rather than the event
		e.BytesPerSecond, e.Percent, e.ETASeconds = 0, 0, 0
		b, _ = json.Marshal(e)
	}
	_, _ = s.w.Write(append(b, '\n'))
}

// Write prints one JSON document (list, info) followed by a newline.
func Write(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// NewReadTest converts a read-test result.
func NewReadTest(res *readtest.Result) *ReadTest {
	cfg := res.Config
	rt := &ReadTest{
		Mode: "samples", Interrupted: res.Interrupted, BytesRead: res.BytesRead, DiskBytes: cfg.Size,
		DurationSeconds: res.Elapsed.Seconds(), AvgBytesPerSec: res.AvgRate(),
		ReadErrors: []Offset{}, SlowReads: []int64{}, SlowThresholdMs: cfg.Slow.Milliseconds(),
		LongestReadMs: res.Longest.Milliseconds(), Sections: []Section{}, Rates: []Rate{}, Dips: []Rate{},
		DipsEvaluated: res.Dips != nil, Level: res.Level.String(), Verdict: res.Verdict,
	}
	if cfg.Full {
		rt.Mode = "full"
	}
	for _, e := range res.Errors {
		rt.ReadErrors = append(rt.ReadErrors, Offset{e.Offset, e.Length, e.Err.Error()})
	}
	rt.SlowReads = append(rt.SlowReads, res.Slow...)
	for _, s := range res.Sections {
		rt.Sections = append(rt.Sections, Section{s.Label, s.Bytes, s.Rate})
	}
	for i, r := range res.Rates {
		rt.Rates = append(rt.Rates, Rate{Offset: res.RateOffsets[i], BytesPerSecond: r})
	}
	for _, d := range res.Dips {
		rt.Dips = append(rt.Dips, Rate{Offset: d.Offset, BytesPerSecond: d.Rate, Expected: d.Expected})
	}
	return rt
}
