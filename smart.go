// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
)

// SmartData is the subset of `smartctl --json -x` output we use.
type SmartData struct {
	Source string `json:"-"` // where the data came from (shown in the report)
	// Raw holds the unmodified data sectors as returned by the drive
	// (e.g. "ata_identify", "nvme_smart_log"); used for cloud uploads.
	Raw map[string][]byte `json:"-"`
	// SmartctlJSON is smartctl's original output when smartctl was the source.
	SmartctlJSON []byte `json:"-"`
	// Cross-check logs (ATA Device Statistics, Seagate FARM) and the drive
	// database's known-issue warning for this model/firmware.
	DevStats  *DevStats `json:"-"`
	Farm      *FarmInfo `json:"-"`
	DBWarning string    `json:"-"`

	Smartctl struct {
		ExitStatus int `json:"exit_status"`
		Messages   []struct {
			String   string `json:"string"`
			Severity string `json:"severity"`
		} `json:"messages"`
	} `json:"smartctl"`
	Device struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Protocol string `json:"protocol"`
	} `json:"device"`
	ModelFamily     string `json:"model_family"`
	ModelName       string `json:"model_name"`
	SerialNumber    string `json:"serial_number"`
	FirmwareVersion string `json:"firmware_version"`
	UserCapacity    struct {
		Bytes int64 `json:"bytes"`
	} `json:"user_capacity"`
	LogicalBlockSize  int   `json:"logical_block_size"`
	NvmeTotalCapacity int64 `json:"nvme_total_capacity"`
	RotationRate      *int  `json:"rotation_rate"`
	FormFactor        struct {
		Name string `json:"name"`
	} `json:"form_factor"`
	SataVersion struct {
		String string `json:"string"`
	} `json:"sata_version"`
	InterfaceSpeed struct {
		Max struct {
			String string `json:"string"`
		} `json:"max"`
		Current struct {
			String string `json:"string"`
		} `json:"current"`
	} `json:"interface_speed"`
	SmartStatus *struct {
		Passed bool `json:"passed"`
	} `json:"smart_status"`
	Temperature *struct {
		Current int `json:"current"`
	} `json:"temperature"`
	PowerOnTime *struct {
		Hours   int64 `json:"hours"`
		Minutes int   `json:"minutes"`
	} `json:"power_on_time"`
	PowerCycleCount    *int64 `json:"power_cycle_count"`
	AtaSmartAttributes struct {
		Table []AtaAttr `json:"table"`
	} `json:"ata_smart_attributes"`
	// Self-test execution state and expected durations (byte 363 / 372-376 of SMART data).
	AtaSmartData     *AtaSmartDataInfo `json:"ata_smart_data"`
	AtaSmartErrorLog struct {
		Summary struct {
			Count int `json:"count"`
		} `json:"summary"`
		Extended struct {
			Count int `json:"count"`
		} `json:"extended"`
	} `json:"ata_smart_error_log"`
	AtaSmartSelfTestLog struct {
		Standard struct {
			Table []SelfTest `json:"table"`
		} `json:"standard"`
		Extended struct {
			Table []SelfTest `json:"table"`
		} `json:"extended"`
	} `json:"ata_smart_self_test_log"`
	NvmeLog *NvmeHealth `json:"nvme_smart_health_information_log"`
}

// AtaSmartDataInfo is the self-test part of the SMART data sector.
type AtaSmartDataInfo struct {
	SelfTest struct {
		Status struct {
			Value            int    `json:"value"`
			String           string `json:"string"`
			RemainingPercent *int   `json:"remaining_percent"`
		} `json:"status"`
		PollingMinutes struct {
			Short    int `json:"short"`
			Extended int `json:"extended"`
		} `json:"polling_minutes"`
	} `json:"self_test"`
}

type AtaAttr struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Value      int    `json:"value"`
	Worst      int    `json:"worst"`
	Thresh     int    `json:"thresh"`
	WhenFailed string `json:"when_failed"`
	Flags      struct {
		Prefailure bool `json:"prefailure"`
	} `json:"flags"`
	Raw struct {
		Value  int64  `json:"value"`
		String string `json:"string"`
	} `json:"raw"`
}

type SelfTest struct {
	Type struct {
		String string `json:"string"`
	} `json:"type"`
	Status struct {
		String string `json:"string"`
		Passed *bool  `json:"passed"`
	} `json:"status"`
	LifetimeHours int64 `json:"lifetime_hours"`
}

type NvmeHealth struct {
	CriticalWarning         int   `json:"critical_warning"`
	Temperature             int   `json:"temperature"`
	AvailableSpare          int   `json:"available_spare"`
	AvailableSpareThreshold int   `json:"available_spare_threshold"`
	PercentageUsed          int   `json:"percentage_used"`
	DataUnitsRead           int64 `json:"data_units_read"`
	DataUnitsWritten        int64 `json:"data_units_written"`
	PowerCycles             int64 `json:"power_cycles"`
	PowerOnHours            int64 `json:"power_on_hours"`
	UnsafeShutdowns         int64 `json:"unsafe_shutdowns"`
	MediaErrors             int64 `json:"media_errors"`
	NumErrLogEntries        int64 `json:"num_err_log_entries"`
	// Minutes the composite temperature was above the warning / critical threshold.
	WarningTempMinutes  int64 `json:"warning_temp_time"`
	CriticalTempMinutes int64 `json:"critical_comp_time"`
	// Additional temperature sensors in °C (only those the drive reports).
	TempSensors []int `json:"temperature_sensors,omitempty"`
	// Thermal management: number of throttling transitions and seconds spent throttled.
	ThermalTransitions1 int64 `json:"thermal_temp1_transition_count"`
	ThermalTransitions2 int64 `json:"thermal_temp2_transition_count"`
	ThermalSeconds1     int64 `json:"thermal_temp1_total_time"`
	ThermalSeconds2     int64 `json:"thermal_temp2_total_time"`
}

var errNoSmartctl = errors.New("smartctl not found – install it with: smartdisk install")

func smartctlPath() string {
	if p, err := exec.LookPath("smartctl"); err == nil {
		return p
	}
	// sudo often resets PATH; check the usual install locations.
	for _, p := range []string{"/opt/homebrew/bin/smartctl", "/usr/local/bin/smartctl", "/opt/local/sbin/smartctl"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func (s *SmartData) hasSMART() bool {
	return s != nil && (s.NvmeLog != nil || len(s.AtaSmartAttributes.Table) > 0 || s.SmartStatus != nil)
}

func (s *SmartData) attr(id int) *AtaAttr {
	for i := range s.AtaSmartAttributes.Table {
		if s.AtaSmartAttributes.Table[i].ID == id {
			return &s.AtaSmartAttributes.Table[i]
		}
	}
	return nil
}

func (s *SmartData) selfTests() []SelfTest {
	if t := s.AtaSmartSelfTestLog.Extended.Table; len(t) > 0 {
		return t
	}
	return s.AtaSmartSelfTestLog.Standard.Table
}

func (s *SmartData) errorLogCount() int {
	if c := s.AtaSmartErrorLog.Extended.Count; c > 0 {
		return c
	}
	return s.AtaSmartErrorLog.Summary.Count
}

// readSmart reads SMART data natively through IOKit; smartctl is only used
// as a fallback when it is installed and the native path did not work.
func readSmart(id string) (*SmartData, error) {
	s, err := readNativeSMART(id)
	if err == nil {
		s.Source = "macOS IOKit"
		return s, nil
	}
	if smartctlPath() == "" {
		return nil, err
	}
	if s2, err2 := readSmartctl(id); s2.hasSMART() {
		s2.Source = "smartctl"
		return s2, err2
	}
	return nil, err
}

// readSmartctl queries smartctl. smartctl's exit status is a bitmask where only
// bits 0/1 mean "could not talk to the device"; the rest describe disk state.
func readSmartctl(id string) (*SmartData, error) {
	bin := smartctlPath()
	if bin == "" {
		return nil, errNoSmartctl
	}
	out, err := exec.Command(bin, "--json", "-x", id).Output()
	if len(out) == 0 {
		return nil, fmt.Errorf("smartctl produced no output: %v", err)
	}
	var s SmartData
	if jerr := json.Unmarshal(out, &s); jerr != nil {
		return nil, fmt.Errorf("cannot parse smartctl output: %w", jerr)
	}
	s.SmartctlJSON = out
	if s.Smartctl.ExitStatus&0x3 != 0 && !s.hasSMART() {
		msg := "device does not respond to SMART commands"
		for _, m := range s.Smartctl.Messages {
			if m.Severity == "error" {
				msg = m.String
				break
			}
		}
		return &s, errors.New(msg)
	}
	return &s, nil
}

// bytesRead / bytesWritten return lifetime host I/O in bytes, or -1.
func (s *SmartData) bytesRead() int64 {
	if s.NvmeLog != nil {
		return s.NvmeLog.DataUnitsRead * 512000
	}
	if a := s.attr(242); a != nil && a.Name == "Total_LBAs_Read" {
		return a.Raw.Value * 512
	}
	if d := s.DevStats; d != nil && d.LogicalSectorsRead != nil {
		return *d.LogicalSectorsRead * int64(s.blockSize())
	}
	return -1
}

func (s *SmartData) bytesWritten() int64 {
	if s.NvmeLog != nil {
		return s.NvmeLog.DataUnitsWritten * 512000
	}
	if a := s.attr(241); a != nil && a.Name == "Total_LBAs_Written" {
		return a.Raw.Value * 512
	}
	if d := s.DevStats; d != nil && d.LogicalSectorsWritten != nil {
		return *d.LogicalSectorsWritten * int64(s.blockSize())
	}
	return -1
}

func (s *SmartData) blockSize() int {
	if s.LogicalBlockSize > 0 {
		return s.LogicalBlockSize
	}
	return 512
}
