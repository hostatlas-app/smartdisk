// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"fmt"
	"regexp"
	"strings"
)

type Level int

const (
	LevelUnknown Level = iota
	LevelGood
	LevelCaution
	LevelBad
)

func (l Level) label() string {
	switch l {
	case LevelGood:
		return "GOOD"
	case LevelCaution:
		return "CAUTION"
	case LevelBad:
		return "BAD"
	}
	return "UNKNOWN"
}

func (l Level) color() string {
	switch l {
	case LevelGood:
		return cGreen
	case LevelCaution:
		return cYellow
	case LevelBad:
		return cRed
	}
	return cDim
}

// Health is a CrystalDiskInfo-style verdict.
type Health struct {
	Level       Level
	Reasons     []string // why the level is above GOOD
	Hints       []string // noteworthy, but not a health problem
	LifePercent int      // remaining SSD life, -1 if unknown
}

func (h *Health) raise(l Level, format string, a ...any) {
	if l > h.Level {
		h.Level = l
	}
	h.Reasons = append(h.Reasons, fmt.Sprintf(format, a...))
}

func (h *Health) hint(format string, a ...any) {
	h.Hints = append(h.Hints, fmt.Sprintf(format, a...))
}

// criticalAttrs are the ATA attributes CrystalDiskInfo uses for "Caution":
// any non-zero raw value means the surface already has known defects.
var criticalAttrs = map[int]string{
	5:   "reallocated (bad) sectors",
	197: "sectors pending reallocation (unstable)",
	198: "uncorrectable sectors",
}

var nvmeWarnings = []string{
	"available spare below threshold",
	"temperature outside the allowed range",
	"reliability degraded (too many media errors)",
	"drive has been put into read-only mode",
	"volatile memory backup failed",
	"persistent memory region is read-only",
}

func evaluate(s *SmartData) Health {
	h := Health{Level: LevelUnknown, LifePercent: -1}
	if !s.hasSMART() {
		return h
	}
	h.Level = LevelGood

	if s.SmartStatus != nil && !s.SmartStatus.Passed {
		h.raise(LevelBad, "SMART overall status: FAILED – the drive predicts its own failure")
	}

	if n := s.NvmeLog; n != nil {
		for bit, msg := range nvmeWarnings {
			if n.CriticalWarning&(1<<bit) != 0 {
				h.raise(LevelBad, "NVMe critical warning: %s", msg)
			}
		}
		if n.MediaErrors > 0 {
			h.raise(LevelCaution, "%s media/data integrity errors", thousands(n.MediaErrors))
		}
		h.LifePercent = clamp(100-n.PercentageUsed, 0, 100)
		if n.PercentageUsed >= 90 {
			h.raise(LevelCaution, "%d %% of rated endurance used", n.PercentageUsed)
		}
		if n.NumErrLogEntries > 0 {
			h.hint("%s entries in the NVMe error log (often harmless, e.g. rejected commands)", thousands(n.NumErrLogEntries))
		}
	}

	ssd := s.RotationRate != nil && *s.RotationRate == 0
	for _, a := range s.AtaSmartAttributes.Table {
		switch a.WhenFailed {
		case "now", "FAILING_NOW":
			h.raise(LevelBad, "attribute %02X (%s) is at or below the vendor threshold", a.ID, a.Name)
		case "past", "In_the_past":
			h.raise(LevelCaution, "attribute %02X (%s) was at or below the threshold in the past", a.ID, a.Name)
		}
		raw := a.Raw.Value
		if msg, ok := criticalAttrs[a.ID]; ok && raw > 0 {
			h.raise(LevelCaution, "%s %s", thousands(raw), msg)
		}
		switch a.ID {
		case 10:
			if raw > 0 {
				h.hint("%s spin-up retries – check the motor or power supply", thousands(raw))
			}
		case 187:
			if raw > 0 {
				h.hint("%s reported uncorrectable errors", thousands(raw))
			}
		case 199:
			if raw > 0 {
				h.hint("%s interface CRC errors – usually the cable or adapter, not the disk itself", thousands(raw))
			}
		}
		if ssd && h.LifePercent < 0 && isLifeAttr(a.Name) {
			h.LifePercent = clamp(a.Value, 0, 100)
		}
	}

	if tests := s.selfTests(); len(tests) > 0 {
		last := tests[0]
		if last.Status.Passed != nil && !*last.Status.Passed {
			h.raise(LevelCaution, "last self-test failed (%s, at %s h): %s",
				last.Type.String, thousands(last.LifetimeHours), last.Status.String)
		}
	}
	if c := s.errorLogCount(); c > 0 {
		h.hint("%s entries in the ATA error log", thousands(int64(c)))
	}
	if s.Temperature != nil {
		t := s.Temperature.Current
		if !ssd && s.NvmeLog == nil && t >= 55 {
			h.hint("%d °C is warm for a hard disk (ideally below 45 °C)", t)
		} else if t >= 70 {
			h.hint("temperature %d °C is high", t)
		}
	}
	crossChecks(&h, s, ssd)
	return h
}

// hourSource is one independent record of a drive's power-on hours.
type hourSource struct {
	Name  string
	Hours int64
}

// hourSources lists SMART attribute 9 first, then the independent logs.
func hourSources(s *SmartData) []hourSource {
	var out []hourSource
	if s.PowerOnTime != nil {
		out = append(out, hourSource{"SMART", s.PowerOnTime.Hours})
	}
	if s.DevStats != nil && s.DevStats.PowerOnHours != nil {
		out = append(out, hourSource{"device statistics", *s.DevStats.PowerOnHours})
	}
	if s.Farm != nil && s.Farm.PowerOnHours > 0 {
		out = append(out, hourSource{"Seagate FARM log", s.Farm.PowerOnHours})
	}
	return out
}

// hoursMismatch reports whether another source shows clearly more hours than
// SMART – the signature of SMART values that were reset. A little slack covers
// counters that are updated at different times.
func hoursMismatch(smart, other int64) bool {
	return other > smart+max(48, smart/10)
}

// realHours returns the highest power-on hours of all sources (the most
// trustworthy value when SMART was reset).
func realHours(s *SmartData) int64 {
	var m int64 = -1
	for _, src := range hourSources(s) {
		m = max(m, src.Hours)
	}
	return m
}

var smrRe = regexp.MustCompile(`\bSMR\b`)
var cmrRe = regexp.MustCompile(`\bCMR\b`)

// recording returns "SMR", "CMR" or "" (unknown), from FARM or the drive database.
func recording(s *SmartData) string {
	if s.Farm != nil && s.Farm.Recording != "" {
		return s.Farm.Recording
	}
	switch {
	case smrRe.MatchString(s.ModelFamily):
		return "SMR"
	case cmrRe.MatchString(s.ModelFamily):
		return "CMR"
	}
	return ""
}

// crossChecks adds the checks against Device Statistics, FARM, the drive
// database and usage counters.
func crossChecks(h *Health, s *SmartData, ssd bool) {
	src := hourSources(s)
	if len(src) > 1 && src[0].Name == "SMART" {
		for _, o := range src[1:] {
			if hoursMismatch(src[0].Hours, o.Hours) {
				h.raise(LevelCaution, "SMART shows %s power-on hours, but the %s shows %s h – the SMART data was probably reset",
					thousands(src[0].Hours), o.Name, thousands(o.Hours))
			}
		}
	}
	if f := s.Farm; f != nil {
		if s.PowerCycleCount != nil && f.PowerCycles > *s.PowerCycleCount+max(10, *s.PowerCycleCount/10) {
			h.raise(LevelCaution, "SMART shows %s power cycles, but the Seagate FARM log shows %s – the SMART data was probably reset",
				thousands(*s.PowerCycleCount), thousands(f.PowerCycles))
		}
		if f.Serial != "" && normaliseKey(f.Serial) != normaliseKey(s.SerialNumber) {
			h.raise(LevelCaution, "the serial number in the FARM log (%s) differs from the reported one (%s)", f.Serial, s.SerialNumber)
		}
	}
	if d := s.DevStats; d != nil {
		if d.ReportedUncorrectable != nil && *d.ReportedUncorrectable > 0 {
			h.hint("%s uncorrectable errors reported in the device statistics", thousands(*d.ReportedUncorrectable))
		}
		if d.OverTempMinutes != nil && *d.OverTempMinutes > 0 {
			h.hint("ran %s min above its specified maximum temperature", thousands(*d.OverTempMinutes))
		}
		if h.LifePercent < 0 && d.EnduranceUsedPercent != nil {
			h.LifePercent = clamp(100-int(*d.EnduranceUsedPercent), 0, 100)
		}
	}
	if n := s.NvmeLog; n != nil {
		if n.CriticalTempMinutes > 0 {
			h.hint("ran %s min above its critical temperature", thousands(n.CriticalTempMinutes))
		} else if n.WarningTempMinutes > 0 {
			h.hint("ran %s min above its warning temperature", thousands(n.WarningTempMinutes))
		}
	}
	if a := s.attr(193); a != nil && a.Name == "Load_Cycle_Count" && a.Raw.Value > 300000 && !ssd {
		h.hint("%s head load cycles – many drives are rated for 300,000–600,000", thousands(a.Raw.Value))
	}
	if recording(s) == "SMR" {
		h.hint("SMR (shingled) recording – slow sustained writes, not recommended for RAID/NAS")
	}
	if s.DBWarning != "" {
		h.hint("known issue for this model/firmware (smartmontools drive database): %s", oneLine(s.DBWarning))
	}
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// usageProfile describes how a drive was used, from hours per power cycle.
func usageProfile(hours, cycles int64) string {
	if hours <= 0 || cycles <= 0 {
		return ""
	}
	per := float64(hours) / float64(cycles)
	kind := "mostly short sessions (frequently switched on and off)"
	switch {
	case per >= 24:
		kind = "mostly continuous operation (server / NAS)"
	case per >= 4:
		kind = "regular desktop or external-drive use"
	}
	return fmt.Sprintf("≈ %.1f h per power-on – %s", per, kind)
}

func isLifeAttr(name string) bool {
	for _, k := range []string{"Life_Left", "Wearout", "Remaining_Lifetime", "Lifetime_Remain"} {
		if strings.Contains(name, k) {
			return true
		}
	}
	return false
}

func clamp(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
