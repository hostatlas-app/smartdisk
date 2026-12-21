// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package health rates a drive GOOD / CAUTION / BAD in the spirit of
// CrystalDiskInfo, and cross-checks SMART against the drive's independent
// logs to detect reset SMART values.
package health

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/smart"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

// Level is the overall rating; higher is worse.
type Level int

const (
	Unknown Level = iota
	Good
	Caution
	Bad
)

// String is the label shown to users.
func (l Level) String() string {
	switch l {
	case Good:
		return "GOOD"
	case Caution:
		return "CAUTION"
	case Bad:
		return "BAD"
	}
	return "UNKNOWN"
}

// Result is a rating with the reasons behind it.
type Result struct {
	Level       Level
	Reasons     []string // why the level is above GOOD
	Hints       []string // noteworthy, but not a health problem
	LifePercent int      // remaining SSD life, -1 if unknown
}

func (r *Result) raise(l Level, format string, a ...any) {
	if l > r.Level {
		r.Level = l
	}
	r.Reasons = append(r.Reasons, fmt.Sprintf(format, a...))
}

func (r *Result) hint(format string, a ...any) {
	r.Hints = append(r.Hints, fmt.Sprintf(format, a...))
}

// CriticalAttrs are the ATA attributes CrystalDiskInfo uses for "Caution":
// any non-zero raw value means the surface already has known defects.
var CriticalAttrs = map[int]string{
	5:   "reallocated (bad) sectors",
	197: "sectors pending reallocation (unstable)",
	198: "uncorrectable sectors",
}

// nvmeWarnings names the bits of the NVMe critical warning byte.
var nvmeWarnings = []string{
	"available spare below threshold",
	"temperature outside the allowed range",
	"reliability degraded (too many media errors)",
	"drive has been put into read-only mode",
	"volatile memory backup failed",
	"persistent memory region is read-only",
}

var th = term.Thousands

// Evaluate rates a drive. Without SMART data the level is Unknown.
func Evaluate(d *smart.Data) Result {
	r := Result{Level: Unknown, LifePercent: -1}
	if !d.HasSMART() {
		return r
	}
	r.Level = Good

	if d.SmartStatus != nil && !d.SmartStatus.Passed {
		r.raise(Bad, "SMART overall status: FAILED – the drive predicts its own failure")
	}
	if n := d.NvmeLog; n != nil {
		evaluateNVMe(&r, n)
	}
	ssd := d.RotationRate != nil && *d.RotationRate == 0
	evaluateAttributes(&r, d, ssd)

	if tests := d.SelfTests(); len(tests) > 0 {
		if last := tests[0]; last.Status.Passed != nil && !*last.Status.Passed {
			r.raise(Caution, "last self-test failed (%s, at %s h): %s",
				last.Type.String, th(last.LifetimeHours), last.Status.String)
		}
	}
	if c := d.ErrorLogCount(); c > 0 {
		r.hint("%s errors in the drive's ATA error log", th(int64(c)))
	}
	if d.Temperature != nil {
		t := d.Temperature.Current
		if !ssd && d.NvmeLog == nil && t >= 55 {
			r.hint("%d °C is warm for a hard disk (ideally below 45 °C)", t)
		} else if t >= 70 {
			r.hint("temperature %d °C is high", t)
		}
	}
	crossChecks(&r, d, ssd)
	return r
}

func evaluateNVMe(r *Result, n *smart.NvmeHealth) {
	for bit, msg := range nvmeWarnings {
		if n.CriticalWarning&(1<<bit) != 0 {
			r.raise(Bad, "NVMe critical warning: %s", msg)
		}
	}
	if n.MediaErrors > 0 {
		r.raise(Caution, "%s media/data integrity errors", th(n.MediaErrors))
	}
	r.LifePercent = clamp(100-n.PercentageUsed, 0, 100)
	if n.PercentageUsed >= 90 {
		r.raise(Caution, "%d %% of rated endurance used", n.PercentageUsed)
	}
	if n.NumErrLogEntries > 0 {
		r.hint("%s entries in the NVMe error log (often harmless, e.g. rejected commands)", th(n.NumErrLogEntries))
	}
}

func evaluateAttributes(r *Result, d *smart.Data, ssd bool) {
	for _, a := range d.AtaSmartAttributes.Table {
		switch a.WhenFailed {
		case "now", "FAILING_NOW":
			r.raise(Bad, "attribute %02X (%s) is at or below the vendor threshold", a.ID, a.Name)
		case "past", "In_the_past":
			r.raise(Caution, "attribute %02X (%s) was at or below the threshold in the past", a.ID, a.Name)
		}
		raw := a.Raw.Value
		if msg, ok := CriticalAttrs[a.ID]; ok && raw > 0 {
			r.raise(Caution, "%s %s", th(raw), msg)
		}
		switch {
		case a.ID == 10 && raw > 0:
			r.hint("%s spin-up retries – check the motor or power supply", th(raw))
		case a.ID == 187 && raw > 0:
			r.hint("%s reported uncorrectable errors", th(raw))
		case a.ID == 199 && raw > 0:
			r.hint("%s interface CRC errors – usually the cable or adapter, not the disk itself", th(raw))
		}
		if ssd && r.LifePercent < 0 && isLifeAttr(a.Name) {
			r.LifePercent = clamp(a.Value, 0, 100)
		}
	}
}

// HourSource is one independent record of a drive's power-on hours.
type HourSource struct {
	Name  string
	Hours int64
}

// HourSources lists SMART attribute 9 first, then the independent logs.
func HourSources(d *smart.Data) []HourSource {
	var out []HourSource
	if d.PowerOnTime != nil {
		out = append(out, HourSource{"SMART", d.PowerOnTime.Hours})
	}
	if d.DevStats != nil && d.DevStats.PowerOnHours != nil {
		out = append(out, HourSource{"device statistics", *d.DevStats.PowerOnHours})
	}
	if d.Farm != nil && d.Farm.PowerOnHours > 0 {
		out = append(out, HourSource{"Seagate FARM log", d.Farm.PowerOnHours})
	}
	return out
}

// HoursMismatch reports whether another source shows clearly more hours than
// SMART – the signature of reset SMART values. The slack (48 h and 10 %)
// covers counters that are updated at different times.
func HoursMismatch(smartHours, other int64) bool {
	return other > smartHours+max(48, smartHours/10)
}

// RealHours is the highest power-on hours of all sources (the most
// trustworthy value when SMART was reset), or -1.
func RealHours(d *smart.Data) int64 {
	var m int64 = -1
	for _, s := range HourSources(d) {
		m = max(m, s.Hours)
	}
	return m
}

var (
	smrRe = regexp.MustCompile(`\bSMR\b`)
	cmrRe = regexp.MustCompile(`\bCMR\b`)
)

// RealCycles is the highest power-cycle count of SMART, Device Statistics and
// FARM (or -1), so that usage figures stay meaningful when SMART was reset.
func RealCycles(d *smart.Data) int64 {
	var m int64 = -1
	if d.PowerCycleCount != nil {
		m = *d.PowerCycleCount
	}
	if d.DevStats != nil && d.DevStats.PowerOnResets != nil {
		m = max(m, *d.DevStats.PowerOnResets)
	}
	if d.Farm != nil && d.Farm.PowerCycles > 0 {
		m = max(m, d.Farm.PowerCycles)
	}
	return m
}

// Recording returns "SMR", "CMR" or "" (unknown), from FARM or the drive database.
func Recording(d *smart.Data) string {
	if d.Farm != nil && d.Farm.Recording != "" {
		return d.Farm.Recording
	}
	switch {
	case smrRe.MatchString(d.ModelFamily):
		return "SMR"
	case cmrRe.MatchString(d.ModelFamily):
		return "CMR"
	}
	return ""
}

// ResetSigns lists where SMART contradicts the drive's independent logs –
// signs that the SMART values were reset to hide the drive's age.
func ResetSigns(d *smart.Data) []string {
	var out []string
	if src := HourSources(d); len(src) > 1 && src[0].Name == "SMART" {
		for _, o := range src[1:] {
			if HoursMismatch(src[0].Hours, o.Hours) {
				out = append(out, fmt.Sprintf("SMART shows %s power-on hours, but the %s shows %s h – the SMART data was probably reset",
					th(src[0].Hours), o.Name, th(o.Hours)))
			}
		}
	}
	if f := d.Farm; f != nil {
		if c := d.PowerCycleCount; c != nil && f.PowerCycles > *c+max(10, *c/10) {
			out = append(out, fmt.Sprintf("SMART shows %s power cycles, but the Seagate FARM log shows %s – the SMART data was probably reset",
				th(*c), th(f.PowerCycles)))
		}
		if f.Serial != "" && !sameSerial(f.Serial, d.SerialNumber) {
			out = append(out, fmt.Sprintf("the serial number in the FARM log (%s) differs from the reported one (%s)", f.Serial, d.SerialNumber))
		}
	}
	return out
}

// crossChecks compares SMART with Device Statistics and FARM and adds notes
// from the drive database and usage counters.
func crossChecks(r *Result, d *smart.Data, ssd bool) {
	for _, sign := range ResetSigns(d) {
		r.raise(Caution, "%s", sign)
	}
	if s := d.DevStats; s != nil {
		if v := s.ReportedUncorrectable; v != nil && *v > 0 {
			r.hint("%s uncorrectable errors reported in the device statistics", th(*v))
		}
		if v := s.OverTempMinutes; v != nil && *v > 0 {
			r.hint("ran %s min above its specified maximum temperature", th(*v))
		}
		if r.LifePercent < 0 && s.EnduranceUsedPercent != nil {
			r.LifePercent = clamp(100-int(*s.EnduranceUsedPercent), 0, 100)
		}
	}
	if n := d.NvmeLog; n != nil {
		if n.CriticalTempMinutes > 0 {
			r.hint("ran %s min above its critical temperature", th(n.CriticalTempMinutes))
		} else if n.WarningTempMinutes > 0 {
			r.hint("ran %s min above its warning temperature", th(n.WarningTempMinutes))
		}
	}
	if a := d.Attr(193); a != nil && a.Name == "Load_Cycle_Count" && a.Raw.Value > 300000 && !ssd {
		r.hint("%s head load cycles – many drives are rated for 300,000–600,000", th(a.Raw.Value))
	}
	if Recording(d) == "SMR" {
		r.hint("SMR (shingled) recording – slow sustained writes, not recommended for RAID/NAS")
	}
	if d.DBWarning != "" {
		r.hint("known issue for this model/firmware (smartmontools drive database): %s", strings.Join(strings.Fields(d.DBWarning), " "))
	}
}

func sameSerial(a, b string) bool {
	norm := func(s string) string { return strings.ToUpper(strings.Join(strings.Fields(s), "")) }
	return norm(a) == norm(b)
}

// UsageProfile describes how a drive was used, from hours per power cycle.
func UsageProfile(hours, cycles int64) string {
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

func clamp(v, lo, hi int) int { return min(max(v, lo), hi) }
