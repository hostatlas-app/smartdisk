// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package report renders disk lists and health reports for the terminal (and,
// via ANSI-colored text, for the PDF export).
package report

import (
	"fmt"
	"io"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/driveid"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/smart"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

// LabelWidth is the width of the label column.
const LabelWidth = 24

// headerWidth is the total width of a section header line.
const headerWidth = 72

// Printer writes formatted output.
type Printer struct {
	W     io.Writer
	Style term.Style
}

// Paint colors text according to the printer's style.
func (p Printer) Paint(code, s string) string { return p.Style.Paint(code, s) }

// Header prints a section title: "━━ title ━━━━…".
func (p Printer) Header(title string) {
	line := "━━ " + title + " "
	fill := max(headerWidth-term.VisibleLen(line), 3)
	fmt.Fprintln(p.W, p.Paint(term.Bold+term.Cyan, line+strings.Repeat("━", fill)))
}

// Row prints "label  value"; empty values are skipped.
func (p Printer) Row(label, value string) {
	if value == "" {
		return
	}
	fmt.Fprintf(p.W, "  %s%s\n", p.Paint(term.Dim, term.Pad(label, LabelWidth)), value)
}

// Continue prints text aligned with the value column.
func (p Printer) Continue(text string) {
	fmt.Fprintf(p.W, "  %s%s\n", strings.Repeat(" ", LabelWidth), text)
}

// Blank prints an empty line.
func (p Printer) Blank() { fmt.Fprintln(p.W) }

// LevelCode is the color of a health level.
func LevelCode(l health.Level) string {
	switch l {
	case health.Good:
		return term.Green
	case health.Caution:
		return term.Yellow
	case health.Bad:
		return term.Red
	}
	return term.Dim
}

// DiskList prints the disk table; numbered adds selection numbers for the picker.
func (p Printer) DiskList(disks []*disk.Disk, numbered bool) {
	num := func(i int) string {
		switch {
		case !numbered:
			return ""
		case i < 0:
			return term.Pad("#", 4)
		}
		return term.Pad(fmt.Sprintf("%d)", i+1), 4)
	}
	head := []string{term.Pad("DEVICE", 8), term.Pad("SIZE", 10), term.Pad("TYPE", 4), term.Pad("CONNECTION", 30), term.Pad("SMART (OS)", 15), "MODEL"}
	fmt.Fprintln(p.W, p.Paint(term.Bold, num(-1)+strings.Join(head, " ")))
	for i, d := range disks {
		conn := d.Protocol
		if d.USB != nil {
			conn = d.USB.SpeedString()
		}
		conn += " · " + d.Location()
		status := map[string]string{
			"Verified":      p.Paint(term.Green, "ok"),
			"Failing":       p.Paint(term.Red, "FAILING"),
			"Not Supported": p.Paint(term.Dim, "not available"),
		}[d.SMARTStatus]
		if status == "" {
			status = d.SMARTStatus
		}
		model := d.Model
		if d.USB != nil && d.USB.Vendor != "" {
			model = strings.TrimSpace(d.USB.Vendor + " " + d.USB.Product)
		}
		cells := []string{term.Pad(d.ID, 8), term.Pad(term.Bytes(float64(d.Size)), 10), term.Pad(d.Kind(), 4),
			term.Pad(conn, 30), term.Pad(status, 15), model}
		fmt.Fprintln(p.W, strings.TrimRight(num(i)+strings.Join(cells, " "), " "))
	}
}

// Input is everything a report shows about one disk.
type Input struct {
	Disk *disk.Disk
	Data *smart.Data // nil when no SMART data could be read
	Err  error       // why SMART could not be read (optional)
	// USBNote explains why SMART cannot be read over USB for this adapter
	// ("" = smartdisk can try `smartdisk usb`).
	USBNote string
}

// Report prints the health report of one disk and returns its rating.
func (p Printer) Report(in Input) health.Result {
	d, s := in.Disk, in.Data
	model := d.Model
	if s != nil && s.ModelName != "" {
		model = s.ModelName
	}
	if d.ID != "" { // a saved report has no device
		model = d.ID + " · " + model
	}
	p.Header(model)

	h := health.Evaluate(s)
	status := p.Paint(term.Bold+LevelCode(h.Level), "● "+h.Level.String())
	if h.LifePercent >= 0 {
		status += fmt.Sprintf("  (life remaining %d %%)", h.LifePercent)
	}
	p.Row("Health", status)
	for _, r := range h.Reasons {
		p.Continue(p.Paint(LevelCode(h.Level), "▲ "+r))
	}

	p.identity(d, s)
	if !s.HasSMART() {
		p.noSMART(in)
		return h
	}
	p.values(d, s, h)
	if len(s.AtaSmartAttributes.Table) > 0 {
		p.Blank()
		p.AttrTable(s)
	}
	if len(s.ErrorLogEntries()) > 0 {
		p.Blank()
		p.ErrorLogTable(s)
	} else if s.ErrorLogRead() || s.ErrorLogProblem != "" {
		p.Blank()
		p.EmptyErrorLog(s)
	}
	p.Blank()
	return h
}

func (p Printer) identity(d *disk.Disk, s *smart.Data) {
	if s.HasSMART() {
		p.Row("Model", s.ModelName)
		p.Row("Model family", s.ModelFamily)
		p.Row("Serial number", s.SerialNumber)
		p.Row("Drive ID", driveid.ID(s.ModelName, s.SerialNumber))
		p.Row("Firmware", s.FirmwareVersion)
	} else {
		p.Row("Model", d.Model)
	}
	if u := d.USB; u != nil {
		p.Row("USB device", strings.TrimSpace(fmt.Sprintf("%s %s  [%04x:%04x]", u.Vendor, u.Product, u.VendorID, u.ProductID)))
		if !s.HasSMART() && u.Serial != "" {
			serial := u.Serial
			if ds := u.DriveSerial(); ds != "" && ds != u.Serial {
				serial = ds + p.Paint(term.Dim, "  (USB ID "+u.Serial+")")
			}
			p.Row("Serial number", serial)
		}
	}

	capacity := d.Size
	if s != nil && s.UserCapacity.Bytes > 0 {
		capacity = s.UserCapacity.Bytes
	} else if s != nil && s.NvmeTotalCapacity > 0 {
		capacity = s.NvmeTotalCapacity
	}
	p.Row("Capacity", fmt.Sprintf("%s  (%s bytes)", term.Bytes(float64(capacity)), term.Thousands(capacity)))

	typ := d.Kind()
	if typ == "–" {
		typ = "unknown"
	}
	if s != nil && s.RotationRate != nil {
		if *s.RotationRate == 0 {
			typ = "SSD"
		} else {
			typ = fmt.Sprintf("HDD, %s rpm", term.Thousands(int64(*s.RotationRate)))
		}
	}
	if s != nil && s.FormFactor.Name != "" {
		typ += ", " + s.FormFactor.Name
	}
	p.Row("Type", typ)

	iface := d.Protocol
	if d.USB != nil {
		iface = d.USB.SpeedString()
	}
	if s != nil && s.SataVersion.String != "" {
		iface += " · " + s.SataVersion.String
		if s.InterfaceSpeed.Current.String != "" {
			iface += " (current " + s.InterfaceSpeed.Current.String + ")"
		}
	}
	p.Row("Interface", iface+" · "+d.Location())
	if s == nil {
		return
	}
	if s.AtaVersion.String != "" {
		p.Row("Standard", s.AtaVersion.String)
	}
	if len(s.Features) > 0 {
		p.Row("Features", FeatureList(s.Features))
	}
}

// FeatureList writes the supported features, marking those switched off:
// "S.M.A.R.T., NCQ, APM (off)".
func FeatureList(fs []smart.Feature) string {
	names := make([]string, 0, len(fs))
	for _, f := range fs {
		if f.Enabled != nil && !*f.Enabled {
			names = append(names, f.Name+" (off)")
		} else {
			names = append(names, f.Name)
		}
	}
	return strings.Join(names, ", ")
}

func (p Printer) noSMART(in Input) {
	d := in.Disk
	msg := "SMART data not available"
	if in.Err != nil && d.USB == nil {
		msg += ": " + in.Err.Error()
	}
	p.Blank()
	p.Row("SMART", p.Paint(term.Yellow, msg))
	if d.USB != nil {
		usbLine := "Read SMART over USB: sudo smartdisk usb " + d.ID + "  (briefly ejects the drive)"
		if in.USBNote != "" {
			usbLine = "Not readable over USB: " + in.USBNote
		}
		p.Continue(p.Paint(term.Dim, "macOS does not pass SMART commands through to USB drives."))
		p.Continue(p.Paint(term.Dim, usbLine))
		p.Continue(p.Paint(term.Dim, "Check the surface:  sudo smartdisk test "+d.ID))
	}
	p.Blank()
}

func (p Printer) values(d *disk.Disk, s *smart.Data, h health.Result) {
	th := term.Thousands
	if s.Temperature != nil {
		p.Row("Temperature", fmt.Sprintf("%d °C", s.Temperature.Current))
	}
	if s.PowerOnTime != nil {
		p.Row("Power-on hours", term.PowerOn(s.PowerOnTime.Hours))
	}
	if s.PowerCycleCount != nil {
		p.Row("Power cycles", th(*s.PowerCycleCount))
		p.Row("Usage", health.UsageProfile(health.RealHours(s), health.RealCycles(s)))
	}
	p.crossCheck(s)
	switch health.Recording(s) {
	case "SMR":
		p.Row("Recording", "SMR (shingled magnetic recording)")
	case "CMR":
		p.Row("Recording", "CMR (conventional magnetic recording)")
	}
	if s.Farm != nil {
		p.Row("Manufactured", s.Farm.Assembled)
	}
	if ds := s.DevStats; ds != nil && ds.HighestTemp != nil {
		t := fmt.Sprintf("highest %d °C", *ds.HighestTemp)
		if ds.LowestTemp != nil {
			t += fmt.Sprintf(" (lowest %d °C)", *ds.LowestTemp)
		}
		if ds.MaxOperatingTemp != nil {
			t += fmt.Sprintf(", rated max %d °C", *ds.MaxOperatingTemp)
		}
		p.Row("Lifetime temperature", t)
	}
	if n := s.NvmeLog; n != nil {
		p.Row("Thermal history", fmt.Sprintf("%s min above warning, %s min above critical temperature",
			th(n.WarningTempMinutes), th(n.CriticalTempMinutes)))
		if n.ThermalTransitions1+n.ThermalTransitions2 > 0 {
			p.Row("Thermal throttling", fmt.Sprintf("%s times (%s s in total)",
				th(n.ThermalTransitions1+n.ThermalTransitions2), th(n.ThermalSeconds1+n.ThermalSeconds2)))
		}
		if len(n.TempSensors) > 0 {
			ts := make([]string, len(n.TempSensors))
			for i, t := range n.TempSensors {
				ts[i] = fmt.Sprintf("%d °C", t)
			}
			p.Row("Temperature sensors", strings.Join(ts, " · "))
		}
	}
	if d.USB != nil && s.SerialNumber != "" {
		if usb := d.USB.DriveSerial(); usb != "" && driveid.NormalizeKey(usb) != driveid.NormalizeKey(s.SerialNumber) {
			p.Row("Enclosure", p.Paint(term.Yellow, "the enclosure reports serial "+usb+" – the drive inside is "+
				s.SerialNumber+" (it may not be the original drive of this enclosure)"))
		}
	}
	if r := s.BytesRead(); r >= 0 {
		p.Row("Total read", term.Bytes(float64(r)))
	}
	if w := s.BytesWritten(); w >= 0 {
		p.Row("Total written", term.Bytes(float64(w)))
	}
	if n := s.NvmeLog; n != nil {
		p.Row("Available spare", fmt.Sprintf("%d %%  (threshold %d %%)", n.AvailableSpare, n.AvailableSpareThreshold))
		p.Row("Unsafe shutdowns", th(n.UnsafeShutdowns))
		p.Row("Media errors", th(n.MediaErrors))
	}
	if rem, ok := s.SelfTestRunning(); ok {
		p.Row("Self-test", p.Paint(term.Cyan, fmt.Sprintf("running – %d %% remaining", rem)))
	}
	if tests := s.SelfTests(); len(tests) > 0 {
		t := tests[0]
		p.Row("Last self-test", fmt.Sprintf("%s – %s (at %s h)", t.Type.String, t.Status.String, th(t.LifetimeHours)))
	}
	for _, hint := range h.Hints {
		p.Row("Note", p.Paint(term.Yellow, hint))
	}
	p.Row("Data source", p.Paint(term.Dim, s.Source))
}

// crossCheck shows whether the independent power-on hour records agree.
func (p Printer) crossCheck(s *smart.Data) {
	src := health.HourSources(s)
	if len(src) < 2 || src[0].Name != "SMART" {
		return
	}
	parts := make([]string, len(src))
	bad := false
	for i, x := range src {
		parts[i] = fmt.Sprintf("%s %s h", x.Name, term.Thousands(x.Hours))
		if i > 0 && health.HoursMismatch(src[0].Hours, x.Hours) {
			bad = true
		}
	}
	if bad {
		p.Row("Hours cross-check", p.Paint(term.Red, "✗ mismatch – "+strings.Join(parts, " · ")))
	} else {
		p.Row("Hours cross-check", p.Paint(term.Green, "✓ consistent")+" – "+strings.Join(parts, " · "))
	}
}

// AttrTable prints the ATA attribute table; key attributes are marked.
func (p Printer) AttrTable(s *smart.Data) {
	fmt.Fprintln(p.W, p.Paint(term.Bold, fmt.Sprintf("     %-3s %-28s %5s %5s %6s  %s", "ID", "Attribute", "Value", "Worst", "Thresh", "Raw value")))
	for _, a := range s.AtaSmartAttributes.Table {
		_, critical := health.CriticalAttrs[a.ID]
		mark, code := " ", ""
		switch {
		case a.WhenFailed == "now":
			mark, code = "●", term.Red
		case a.WhenFailed == "past", critical && a.Raw.Value > 0:
			mark, code = "●", term.Yellow
		case critical || a.ID == 9:
			mark, code = "●", term.Green
		}
		raw := a.Raw.String
		if raw == "" {
			raw = fmt.Sprint(a.Raw.Value)
		}
		fmt.Fprintf(p.W, "  %s  %-3s %-28s %5d %5d %6d  %s\n", p.Paint(code, mark), fmt.Sprintf("%02X", a.ID), a.Name, a.Value, a.Worst, a.Thresh, raw)
	}
}

// ErrorLogShown is how many logged errors the report lists; --json has all.
const ErrorLogShown = 10

// EmptyErrorLog says that the drive returned an error log without entries,
// or returned none (and why) –
// and, when the device statistics count uncorrectable errors, that the drive
// keeps no details about them.
func (p Printer) EmptyErrorLog(s *smart.Data) {
	line := "ATA error log – empty, the drive has logged no failed command"
	if c := s.ErrorLogCount(); c > 0 {
		line = fmt.Sprintf("ATA error log – %s errors since manufacture, none still logged", term.Thousands(int64(c)))
	} else if !s.ErrorLogRead() {
		line = "ATA error log – not returned by the drive or the USB adapter"
	}
	fmt.Fprintln(p.W, p.Paint(term.Bold, "  "+line))
	if !s.ErrorLogRead() && s.ErrorLogProblem != "" {
		for _, why := range strings.Split(s.ErrorLogProblem, "; ") {
			fmt.Fprintln(p.W, p.Paint(term.Dim, "     "+why))
		}
	}
	if ds := s.DevStats; ds != nil && ds.ReportedUncorrectable != nil && *ds.ReportedUncorrectable > 0 {
		n := term.Thousands(*ds.ReportedUncorrectable)
		if !s.ErrorLogRead() {
			fmt.Fprintln(p.W, p.Paint(term.Dim, fmt.Sprintf("     Without the log there are no details about the %s uncorrectable errors in the device statistics.", n)))
			return
		}
		fmt.Fprintln(p.W, p.Paint(term.Dim, fmt.Sprintf("     The %s uncorrectable errors in the device statistics are only counted there –", n)))
		fmt.Fprintln(p.W, p.Paint(term.Dim, "     the drive keeps no details about them (when, where, which command)."))
	}
}

// ErrorLogTable lists the drive's newest logged errors: when, what went
// wrong, where, and the command that failed.
func (p Printer) ErrorLogTable(s *smart.Data) {
	entries := s.ErrorLogEntries()
	title := "ATA error log"
	if c := s.ErrorLogCount(); c > 0 {
		title += fmt.Sprintf(" – %s errors since manufacture, %s still logged", term.Thousands(int64(c)), term.Thousands(int64(len(entries))))
	}
	fmt.Fprintln(p.W, p.Paint(term.Bold, "  "+title))
	fmt.Fprintln(p.W, p.Paint(term.Bold, fmt.Sprintf("     %-6s %10s  %-14s %-16s  %s", "Error", "Hours", "Type", "LBA", "Failed command")))
	for _, e := range entries[:min(len(entries), ErrorLogShown)] {
		r := e.CompletionRegisters
		kind, lba := r.Kind(), "–"
		if kind == "" {
			kind = fmt.Sprintf("0x%02x", r.Error)
		}
		if r.HasLBA() {
			lba = term.Thousands(r.LBA)
		}
		command := ""
		if n := len(e.PreviousCommands); n > 0 {
			command = e.PreviousCommands[n-1].CommandName
		}
		fmt.Fprintf(p.W, "  %s  %-6s %10s  %-14s %-16s  %s\n", p.Paint(term.Yellow, "●"), fmt.Sprintf("#%d", e.ErrorNumber),
			term.Thousands(e.LifetimeHours), kind, lba, command)
	}
	if len(entries) > ErrorLogShown {
		fmt.Fprintln(p.W, p.Paint(term.Dim, fmt.Sprintf("     … %d more – all of them with their registers: --json", len(entries)-ErrorLogShown)))
	} else {
		fmt.Fprintln(p.W, p.Paint(term.Dim, "     Registers and the commands before each error: --json"))
	}
}
