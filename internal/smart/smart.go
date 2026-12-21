// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package smart holds smartdisk's drive health data model.
//
// The JSON layout deliberately matches `smartctl --json -x`, so smartctl output
// unmarshals directly into Data, and the decoders for raw ATA/NVMe data fill
// the same structure. Values that come from smartdisk's own cross-check logs
// (Device Statistics, Seagate FARM) are kept in separate, non-JSON fields.
package smart

import "strings"

// Data is everything smartdisk knows about one drive's health.
type Data struct {
	// Source names where the data came from ("macOS IOKit", "smartctl", …).
	Source string `json:"-"`
	// Raw holds the unmodified sectors as returned by the drive, keyed by
	// name (e.g. "ata_identify", "nvme_smart_log"); uploaded to the cloud.
	Raw map[string][]byte `json:"-"`
	// SmartctlJSON is smartctl's original output when smartctl was the source.
	SmartctlJSON []byte `json:"-"`
	// ReadErrors holds, by raw-sector name, why an optional log could not be
	// read ("SMART READ LOG 0x01: …"); kept in saved reports.
	ReadErrors map[string]string `json:"-"`
	// ErrorLogProblem says why the drive returned no error log ("" when it
	// returned one, or nothing is known).
	ErrorLogProblem string `json:"-"`
	// DevStats and Farm are independent records used to detect reset SMART data.
	DevStats *DevStats `json:"-"`
	Farm     *Farm     `json:"-"`
	// DBWarning is the drive database's known-issue text for this model/firmware.
	DBWarning string `json:"-"`

	Smartctl          SmartctlInfo `json:"smartctl"`
	Device            DeviceInfo   `json:"device"`
	ModelFamily       string       `json:"model_family"`
	ModelName         string       `json:"model_name"`
	SerialNumber      string       `json:"serial_number"`
	FirmwareVersion   string       `json:"firmware_version"`
	UserCapacity      Capacity     `json:"user_capacity"`
	LogicalBlockSize  int          `json:"logical_block_size"`
	NvmeTotalCapacity int64        `json:"nvme_total_capacity"`
	RotationRate      *int         `json:"rotation_rate"` // 0 = SSD, nil = unknown
	FormFactor        Named        `json:"form_factor"`
	SataVersion       Text         `json:"sata_version"`
	AtaVersion        Text         `json:"ata_version"`
	// Features are the ATA features the drive supports (from IDENTIFY DEVICE).
	Features           []Feature      `json:"-"`
	InterfaceSpeed     InterfaceSpeed `json:"interface_speed"`
	SmartStatus        *Status        `json:"smart_status"`
	Temperature        *Temperature   `json:"temperature"`
	PowerOnTime        *PowerOnTime   `json:"power_on_time"`
	PowerCycleCount    *int64         `json:"power_cycle_count"`
	AtaSmartAttributes AttrTable      `json:"ata_smart_attributes"`
	// AtaSmartData carries the self-test execution state (SMART data byte 363)
	// and the drive's own test duration estimates.
	AtaSmartData        *SelfTestState `json:"ata_smart_data"`
	AtaSmartErrorLog    ErrorLog       `json:"ata_smart_error_log"`
	AtaSmartSelfTestLog SelfTestLog    `json:"ata_smart_self_test_log"`
	NvmeLog             *NvmeHealth    `json:"nvme_smart_health_information_log"`
}

// SmartctlInfo is smartctl's own status block.
type SmartctlInfo struct {
	ExitStatus int       `json:"exit_status"`
	Messages   []Message `json:"messages"`
}

// Message is a smartctl diagnostic.
type Message struct {
	String   string `json:"string"`
	Severity string `json:"severity"`
}

// DeviceInfo describes how the drive was addressed.
type DeviceInfo struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Protocol string `json:"protocol"` // "ATA" or "NVMe"
}

// Capacity is a size in bytes.
type Capacity struct {
	Bytes int64 `json:"bytes"`
}

// Named is a {"name": …} object.
type Named struct {
	Name string `json:"name"`
}

// Text is a {"string": …} object.
type Text struct {
	String string `json:"string"`
}

// Feature is an optional ATA feature the drive supports. Enabled is nil when
// the drive does not report whether it is switched on.
type Feature struct {
	Name    string
	Enabled *bool
}

// InterfaceSpeed is the maximum and negotiated link speed.
type InterfaceSpeed struct {
	Max     Text `json:"max"`
	Current Text `json:"current"`
}

// Status is the drive's overall SMART verdict.
type Status struct {
	Passed bool `json:"passed"`
}

// Temperature is the current drive temperature in °C.
type Temperature struct {
	Current int `json:"current"`
}

// PowerOnTime is the drive's power-on time.
type PowerOnTime struct {
	Hours   int64 `json:"hours"`
	Minutes int   `json:"minutes"`
}

// AttrTable wraps the ATA attribute list.
type AttrTable struct {
	Table []Attr `json:"table"`
}

// Attr is one ATA SMART attribute.
type Attr struct {
	ID         int       `json:"id"`
	Name       string    `json:"name"`
	Value      int       `json:"value"`
	Worst      int       `json:"worst"`
	Thresh     int       `json:"thresh"`
	WhenFailed string    `json:"when_failed"` // "", "now" or "past"
	Flags      AttrFlags `json:"flags"`
	Raw        RawValue  `json:"raw"`
}

// AttrFlags are the attribute flags we evaluate.
type AttrFlags struct {
	Prefailure bool `json:"prefailure"`
}

// RawValue is an attribute's interpreted raw value and its display form.
type RawValue struct {
	Value  int64  `json:"value"`
	String string `json:"string"`
}

// SelfTestState is the self-test part of the SMART data sector.
type SelfTestState struct {
	SelfTest SelfTestExec `json:"self_test"`
}

// SelfTestExec is the execution status and the drive's duration estimates.
type SelfTestExec struct {
	Status         SelfTestExecStatus `json:"status"`
	PollingMinutes PollingMinutes     `json:"polling_minutes"`
}

// SelfTestExecStatus is SMART data byte 363: status nibble and progress.
type SelfTestExecStatus struct {
	Value            int    `json:"value"`
	String           string `json:"string"`
	RemainingPercent *int   `json:"remaining_percent"` // set while a test runs
}

// PollingMinutes are the drive's estimated self-test durations.
type PollingMinutes struct {
	Short    int `json:"short"`
	Extended int `json:"extended"`
}

// ErrorLog holds the ATA error logs: the SMART summary log (0x01) and the
// extended comprehensive log (0x03), in smartctl's JSON layout.
type ErrorLog struct {
	Summary  ErrorTable `json:"summary"`
	Extended ErrorTable `json:"extended"`
}

// ErrorTable is one error log: Count is the drive's total error count (all
// errors since manufacture), Table the entries it still holds, newest first.
type ErrorTable struct {
	Revision int          `json:"revision,omitempty"` // the log's version; > 0: the drive returned the log
	Count    int          `json:"count"`
	Table    []ErrorEntry `json:"table,omitempty"`
}

// Read reports whether the drive returned this log (smartctl writes its
// revision; our decoder sets it from the log's version byte).
func (t ErrorTable) Read() bool { return t.Revision > 0 }

// ErrorEntry is one logged error: the registers the failing command
// completed with and up to five commands before it, the failing one last.
type ErrorEntry struct {
	ErrorNumber         int            `json:"error_number"`
	LifetimeHours       int64          `json:"lifetime_hours"`
	CompletionRegisters ErrorRegisters `json:"completion_registers"`
	ErrorDescription    string         `json:"error_description"`
	PreviousCommands    []ErrorCommand `json:"previous_commands"`
}

// ErrorRegisters are the registers an erroneous command completed with.
type ErrorRegisters struct {
	Error  int   `json:"error"`
	Status int   `json:"status"`
	Count  int   `json:"count"`
	LBA    int64 `json:"lba"`
	Device int   `json:"device"`
}

// errorBits name the error register's bits (ACS: ICRC, UNC, IDNF, ABRT …).
var errorBits = []struct {
	bit  int
	name string
}{
	{0x80, "ICRC"}, {0x40, "UNC"}, {0x20, "MC"}, {0x10, "IDNF"}, {0x08, "MCR"}, {0x04, "ABRT"}, {0x02, "NM"}, {0x01, "AMNF"},
}

// Kind names the error register's set bits ("UNC", "UNC, IDNF"); "" if none.
func (r ErrorRegisters) Kind() string {
	var names []string
	for _, b := range errorBits {
		if r.Error&b.bit != 0 {
			names = append(names, b.name)
		}
	}
	return strings.Join(names, ", ")
}

// HasLBA reports whether the LBA register holds the failing address: for
// unreadable (UNC) and not-found (IDNF) sectors.
func (r ErrorRegisters) HasLBA() bool { return r.Error&0x50 != 0 }

// ErrorCommand is a command in an error log entry, oldest first.
type ErrorCommand struct {
	Registers           CommandRegisters `json:"registers"`
	PowerupMilliseconds int64            `json:"powerup_milliseconds"`
	CommandName         string           `json:"command_name"`
}

// CommandRegisters are the registers a logged command was issued with.
type CommandRegisters struct {
	Command       int   `json:"command"`
	Features      int   `json:"features"`
	Count         int   `json:"count"`
	LBA           int64 `json:"lba"`
	Device        int   `json:"device"`
	DeviceControl int   `json:"device_control"`
}

// SelfTestLog is the self-test history (newest entry first).
type SelfTestLog struct {
	Standard SelfTestTable `json:"standard"`
	Extended SelfTestTable `json:"extended"`
}

// SelfTestTable wraps self-test log entries.
type SelfTestTable struct {
	Table []SelfTest `json:"table"`
}

// SelfTest is one self-test log entry.
type SelfTest struct {
	Type          Text           `json:"type"`
	Status        SelfTestStatus `json:"status"`
	LifetimeHours int64          `json:"lifetime_hours"`
}

// SelfTestStatus is the outcome of a logged self-test; Passed is nil when the
// test was aborted or interrupted (neither passed nor failed).
type SelfTestStatus struct {
	String string `json:"string"`
	Passed *bool  `json:"passed"`
}

// NvmeHealth is the NVMe SMART / Health Information log page.
type NvmeHealth struct {
	CriticalWarning         int   `json:"critical_warning"`
	Temperature             int   `json:"temperature"`
	AvailableSpare          int   `json:"available_spare"`
	AvailableSpareThreshold int   `json:"available_spare_threshold"`
	PercentageUsed          int   `json:"percentage_used"`
	DataUnitsRead           int64 `json:"data_units_read"` // units of 512,000 bytes
	DataUnitsWritten        int64 `json:"data_units_written"`
	PowerCycles             int64 `json:"power_cycles"`
	PowerOnHours            int64 `json:"power_on_hours"`
	UnsafeShutdowns         int64 `json:"unsafe_shutdowns"`
	MediaErrors             int64 `json:"media_errors"`
	NumErrLogEntries        int64 `json:"num_err_log_entries"`
	// Minutes the composite temperature was above the warning / critical threshold.
	WarningTempMinutes  int64 `json:"warning_temp_time"`
	CriticalTempMinutes int64 `json:"critical_comp_time"`
	// Additional temperature sensors in °C (only those the drive implements).
	TempSensors []int `json:"temperature_sensors,omitempty"`
	// Thermal management: throttling transitions and seconds spent throttled.
	ThermalTransitions1 int64 `json:"thermal_temp1_transition_count"`
	ThermalTransitions2 int64 `json:"thermal_temp2_transition_count"`
	ThermalSeconds1     int64 `json:"thermal_temp1_total_time"`
	ThermalSeconds2     int64 `json:"thermal_temp2_total_time"`
}

// DevStats holds the decoded ATA Device Statistics we use (nil = not reported).
type DevStats struct {
	PowerOnHours          *int64 `json:"power_on_hours,omitempty"`
	PowerOnResets         *int64 `json:"power_on_resets,omitempty"`
	LogicalSectorsWritten *int64 `json:"logical_sectors_written,omitempty"`
	LogicalSectorsRead    *int64 `json:"logical_sectors_read,omitempty"`
	SpindleHours          *int64 `json:"spindle_motor_power_on_hours,omitempty"`
	HeadFlyingHours       *int64 `json:"head_flying_hours,omitempty"`
	HeadLoadEvents        *int64 `json:"head_load_events,omitempty"`
	ReallocatedSectors    *int64 `json:"reallocated_logical_sectors,omitempty"`
	ReportedUncorrectable *int64 `json:"reported_uncorrectable_errors,omitempty"`
	CurrentTemp           *int64 `json:"current_temperature_c,omitempty"`
	HighestTemp           *int64 `json:"highest_temperature_c,omitempty"`
	LowestTemp            *int64 `json:"lowest_temperature_c,omitempty"`
	OverTempMinutes       *int64 `json:"time_in_over_temperature_min,omitempty"`
	MaxOperatingTemp      *int64 `json:"specified_max_operating_temperature_c,omitempty"`
	EnduranceUsedPercent  *int64 `json:"percentage_used_endurance,omitempty"`
}

// Farm holds the parts of the Seagate FARM log we use.
type Farm struct {
	PowerOnHours    int64  `json:"power_on_hours"`
	SpindleHours    int64  `json:"spindle_power_on_hours"`
	HeadFlightHours int64  `json:"head_flight_hours"`
	PowerCycles     int64  `json:"power_cycle_count"`
	Serial          string `json:"serial_number"`
	Recording       string `json:"recording,omitempty"` // "SMR" or "CMR"
	Assembled       string `json:"date_of_assembly,omitempty"`
}

// HasSMART reports whether d contains any SMART health information.
func (d *Data) HasSMART() bool {
	return d != nil && (d.NvmeLog != nil || len(d.AtaSmartAttributes.Table) > 0 || d.SmartStatus != nil)
}

// Attr returns the ATA attribute with the given ID, or nil.
func (d *Data) Attr(id int) *Attr {
	if d == nil {
		return nil
	}
	for i := range d.AtaSmartAttributes.Table {
		if d.AtaSmartAttributes.Table[i].ID == id {
			return &d.AtaSmartAttributes.Table[i]
		}
	}
	return nil
}

// SelfTests returns the self-test log, newest first (extended log preferred).
func (d *Data) SelfTests() []SelfTest {
	if d == nil {
		return nil
	}
	if t := d.AtaSmartSelfTestLog.Extended.Table; len(t) > 0 {
		return t
	}
	return d.AtaSmartSelfTestLog.Standard.Table
}

// ErrorLogCount is the number of errors in the ATA error log.
func (d *Data) ErrorLogCount() int {
	if d == nil {
		return 0
	}
	if c := d.AtaSmartErrorLog.Extended.Count; c > 0 {
		return c
	}
	return d.AtaSmartErrorLog.Summary.Count
}

// ErrorLogRead reports whether the drive returned an error log at all – an
// empty one included, which is not the same as no log.
func (d *Data) ErrorLogRead() bool {
	return d != nil && (d.AtaSmartErrorLog.Summary.Read() || d.AtaSmartErrorLog.Extended.Read())
}

// ErrorLogEntries are the logged errors, newest first: those of the
// extended log when it holds any (it keeps more), else the summary log's.
func (d *Data) ErrorLogEntries() []ErrorEntry {
	if d == nil {
		return nil
	}
	if t := d.AtaSmartErrorLog.Extended.Table; len(t) > 0 {
		return t
	}
	return d.AtaSmartErrorLog.Summary.Table
}

// BlockSize is the logical block size (512 if unknown).
func (d *Data) BlockSize() int {
	if d != nil && d.LogicalBlockSize > 0 {
		return d.LogicalBlockSize
	}
	return 512
}

// BytesRead returns the lifetime host reads in bytes, or -1 if unknown.
func (d *Data) BytesRead() int64 {
	return d.hostIO(242, "Total_LBAs_Read", func(n *NvmeHealth) int64 { return n.DataUnitsRead },
		func(s *DevStats) *int64 { return s.LogicalSectorsRead })
}

// BytesWritten returns the lifetime host writes in bytes, or -1 if unknown.
func (d *Data) BytesWritten() int64 {
	return d.hostIO(241, "Total_LBAs_Written", func(n *NvmeHealth) int64 { return n.DataUnitsWritten },
		func(s *DevStats) *int64 { return s.LogicalSectorsWritten })
}

// hostIO prefers NVMe data units, then the ATA LBA attribute, then Device Statistics.
func (d *Data) hostIO(attrID int, attrName string, nvme func(*NvmeHealth) int64, devstat func(*DevStats) *int64) int64 {
	switch {
	case d == nil:
		return -1
	case d.NvmeLog != nil:
		return nvme(d.NvmeLog) * 512000
	}
	if a := d.Attr(attrID); a != nil && a.Name == attrName {
		return a.Raw.Value * 512
	}
	if d.DevStats != nil {
		if v := devstat(d.DevStats); v != nil {
			return *v * int64(d.BlockSize())
		}
	}
	return -1
}

// SelfTestRunning returns the remaining percentage of a running self-test.
func (d *Data) SelfTestRunning() (remaining int, running bool) {
	if d == nil || d.AtaSmartData == nil || d.AtaSmartData.SelfTest.Status.Value>>4 != 0xF {
		return 0, false
	}
	if r := d.AtaSmartData.SelfTest.Status.RemainingPercent; r != nil {
		return *r, true
	}
	return 0, true
}
