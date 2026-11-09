// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// out is where reports are written; the PDF export swaps it for a buffer.
var out io.Writer = os.Stdout

const labelW = 24

func row(label, value string) {
	if value == "" {
		return
	}
	fmt.Fprintf(out, "  %s%s\n", col(cDim, pad(label, labelW)), value)
}

func header(title string) {
	line := "━━ " + title + " "
	n := 72 - visibleLen(line)
	if n < 3 {
		n = 3
	}
	fmt.Fprintln(out, col(cBold+cCyan, line+strings.Repeat("━", n)))
}

// printList prints the disk table; with numbered=true each row gets a
// selection number for the interactive picker.
func printList(disks []*Disk, numbered bool) {
	num := func(i int) string {
		if !numbered {
			return ""
		}
		if i < 0 {
			return pad("#", 4)
		}
		return pad(fmt.Sprintf("%d)", i+1), 4)
	}
	cols := []string{pad("DEVICE", 8), pad("SIZE", 10), pad("TYPE", 4), pad("CONNECTION", 30), pad("SMART (macOS)", 15), "MODEL"}
	fmt.Fprintln(out, col(cBold, num(-1)+strings.Join(cols, " ")))
	for i, d := range disks {
		conn := d.Protocol
		if d.USB != nil {
			conn = d.USB.speedString()
		}
		if d.Internal {
			conn += " · internal"
		} else {
			conn += " · external"
		}
		smart := map[string]string{
			"Verified":      col(cGreen, "ok"),
			"Failing":       col(cRed, "FAILING"),
			"Not Supported": col(cDim, "not available"),
		}[d.SMARTStatus]
		if smart == "" {
			smart = d.SMARTStatus
		}
		model := d.Model
		if d.USB != nil && d.USB.Vendor != "" {
			model = d.USB.Vendor + " " + d.USB.Product
		}
		fmt.Fprintln(out, num(i)+strings.Join([]string{pad(d.ID, 8), pad(humanBytes(float64(d.Size)), 10), pad(d.kind(), 4),
			pad(conn, 30), pad(smart, 15), model}, " "))
	}
}

func printReport(d *Disk, s *SmartData, serr error) {
	model := d.Model
	if s != nil && s.ModelName != "" {
		model = s.ModelName
	}
	header(d.ID + " · " + model)

	h := evaluate(s)
	status := col(cBold+h.Level.color(), "● "+h.Level.label())
	if h.LifePercent >= 0 {
		status += fmt.Sprintf("  (life remaining %d %%)", h.LifePercent)
	}
	row("Health", status)
	for _, r := range h.Reasons {
		fmt.Fprintf(out, "  %s%s\n", strings.Repeat(" ", labelW), col(h.Level.color(), "▲ "+r))
	}

	if s.hasSMART() {
		row("Model", s.ModelName)
		row("Model family", s.ModelFamily)
		row("Serial number", s.SerialNumber)
		row("Drive ID", driveID(s.ModelName, s.SerialNumber))
		row("Firmware", s.FirmwareVersion)
	} else {
		row("Model", d.Model)
	}
	if d.USB != nil {
		u := d.USB
		row("USB device", strings.TrimSpace(fmt.Sprintf("%s %s  [%04x:%04x]", u.Vendor, u.Product, u.VendorID, u.ProductID)))
		if !s.hasSMART() && u.Serial != "" {
			serial := u.Serial
			if dec := decodedSerial(u.Serial); dec != "" {
				serial = dec + col(cDim, "  (USB ID "+u.Serial+")")
			}
			row("Serial number", serial)
		}
	}

	capacity := d.Size
	if s != nil && s.UserCapacity.Bytes > 0 {
		capacity = s.UserCapacity.Bytes
	} else if s != nil && s.NvmeTotalCapacity > 0 {
		capacity = s.NvmeTotalCapacity
	}
	row("Capacity", fmt.Sprintf("%s  (%s bytes)", humanBytes(float64(capacity)), thousands(capacity)))

	typ := d.kind()
	if typ == "–" {
		typ = "unknown"
	}
	if s != nil && s.RotationRate != nil {
		if *s.RotationRate == 0 {
			typ = "SSD"
		} else {
			typ = fmt.Sprintf("HDD, %s rpm", thousands(int64(*s.RotationRate)))
		}
	}
	if s != nil && s.FormFactor.Name != "" {
		typ += ", " + s.FormFactor.Name
	}
	row("Type", typ)

	iface := d.Protocol
	if d.USB != nil {
		iface = d.USB.speedString()
	}
	if s != nil && s.SataVersion.String != "" {
		iface += " · " + s.SataVersion.String
		if s.InterfaceSpeed.Current.String != "" {
			iface += " (current " + s.InterfaceSpeed.Current.String + ")"
		}
	}
	if d.Internal {
		iface += " · internal"
	} else {
		iface += " · external"
	}
	row("Interface", iface)

	if !s.hasSMART() {
		msg := "SMART data not available"
		if serr != nil && d.Protocol != "USB" {
			msg += ": " + serr.Error()
		}
		fmt.Fprintln(out)
		row("SMART", col(cYellow, msg))
		if d.Protocol == "USB" {
			indent := strings.Repeat(" ", labelW+2)
			usbLine := "Read SMART over USB: sudo smartdisk usb " + d.ID + "  (briefly ejects the drive)"
			if why := usbSMARTUnsupported(d); why != "" && d.USB != nil {
				usbLine = "Not readable over USB: " + why
			}
			fmt.Fprintf(out, "  %s%s\n", strings.Repeat(" ", labelW),
				col(cDim, "macOS does not pass SMART commands through to USB drives.\n"+
					indent+usbLine+"\n"+
					indent+"Check the surface:  sudo smartdisk test "+d.ID))
		}
		fmt.Fprintln(out)
		return
	}

	if s.Temperature != nil {
		row("Temperature", fmt.Sprintf("%d °C", s.Temperature.Current))
	}
	if s.PowerOnTime != nil {
		row("Power-on hours", powerOnString(s.PowerOnTime.Hours))
	}
	if s.PowerCycleCount != nil {
		row("Power cycles", thousands(*s.PowerCycleCount))
		row("Usage", usageProfile(realHours(s), *s.PowerCycleCount))
	}
	printCrossChecks(s)
	if rec := recording(s); rec != "" {
		row("Recording", map[string]string{"SMR": "SMR (shingled magnetic recording)", "CMR": "CMR (conventional magnetic recording)"}[rec])
	}
	if s.Farm != nil {
		row("Manufactured", s.Farm.Assembled)
	}
	if d := s.DevStats; d != nil && d.HighestTemp != nil {
		t := fmt.Sprintf("%d °C", *d.HighestTemp)
		if d.LowestTemp != nil {
			t = fmt.Sprintf("%d °C (lowest %d °C)", *d.HighestTemp, *d.LowestTemp)
		}
		if d.MaxOperatingTemp != nil {
			t += fmt.Sprintf(", rated max %d °C", *d.MaxOperatingTemp)
		}
		row("Lifetime temperature", "highest "+t)
	}
	if n := s.NvmeLog; n != nil {
		row("Thermal history", fmt.Sprintf("%s min above warning, %s min above critical temperature",
			thousands(n.WarningTempMinutes), thousands(n.CriticalTempMinutes)))
		if n.ThermalTransitions1+n.ThermalTransitions2 > 0 {
			row("Thermal throttling", fmt.Sprintf("%s times (%s s in total)",
				thousands(n.ThermalTransitions1+n.ThermalTransitions2), thousands(n.ThermalSeconds1+n.ThermalSeconds2)))
		}
		if len(n.TempSensors) > 0 {
			var ts []string
			for _, t := range n.TempSensors {
				ts = append(ts, fmt.Sprintf("%d °C", t))
			}
			row("Temperature sensors", strings.Join(ts, " · "))
		}
	}
	if d.USB != nil && s.SerialNumber != "" && d.USB.Serial != "" {
		usb := decodedSerial(d.USB.Serial)
		if usb == "" {
			usb = d.USB.Serial
		}
		if looksLikeDriveSerial(usb) && normaliseKey(usb) != normaliseKey(s.SerialNumber) {
			row("Enclosure", col(cYellow, "the enclosure reports serial "+usb+" – the drive inside is "+s.SerialNumber+
				" (it may not be the original drive of this enclosure)"))
		}
	}
	if r := s.bytesRead(); r >= 0 {
		row("Total read", humanBytes(float64(r)))
	}
	if w := s.bytesWritten(); w >= 0 {
		row("Total written", humanBytes(float64(w)))
	}
	if n := s.NvmeLog; n != nil {
		row("Available spare", fmt.Sprintf("%d %%  (threshold %d %%)", n.AvailableSpare, n.AvailableSpareThreshold))
		row("Unsafe shutdowns", thousands(n.UnsafeShutdowns))
		row("Media errors", thousands(n.MediaErrors))
	}
	if rem, ok := s.selfTestRunning(); ok {
		row("Self-test", col(cCyan, fmt.Sprintf("running – %d %% remaining", rem)))
	}
	if tests := s.selfTests(); len(tests) > 0 {
		t := tests[0]
		row("Last self-test", fmt.Sprintf("%s – %s (at %s h)", t.Type.String, t.Status.String, thousands(t.LifetimeHours)))
	}
	for _, hnt := range h.Hints {
		row("Note", col(cYellow, hnt))
	}
	row("Data source", col(cDim, s.Source))

	if len(s.AtaSmartAttributes.Table) > 0 {
		printAttrTable(s)
	}
	fmt.Fprintln(out)
}

func printAttrTable(s *SmartData) {
	fmt.Fprintln(out)
	fmt.Fprintln(out, col(cBold, fmt.Sprintf("     %-3s %-28s %5s %5s %6s  %s", "ID", "Attribute", "Value", "Worst", "Thresh", "Raw value")))
	for _, a := range s.AtaSmartAttributes.Table {
		mark, c := " ", ""
		switch {
		case a.WhenFailed == "now":
			mark, c = "●", cRed
		case a.WhenFailed == "past":
			mark, c = "●", cYellow
		case criticalAttrs[a.ID] != "" && a.Raw.Value > 0:
			mark, c = "●", cYellow
		case criticalAttrs[a.ID] != "" || a.ID == 9:
			mark, c = "●", cGreen
		}
		raw := a.Raw.String
		if raw == "" {
			raw = fmt.Sprint(a.Raw.Value)
		}
		line := fmt.Sprintf("%-3s %-28s %5d %5d %6d  %s", fmt.Sprintf("%02X", a.ID), a.Name, a.Value, a.Worst, a.Thresh, raw)
		fmt.Fprintf(out, "  %s  %s\n", col(c, mark), line)
	}
}

// printCrossChecks shows whether the independent power-on hour records agree.
func printCrossChecks(s *SmartData) {
	src := hourSources(s)
	if len(src) < 2 || src[0].Name != "SMART" {
		return
	}
	var parts []string
	bad := false
	for _, x := range src {
		parts = append(parts, fmt.Sprintf("%s %s h", x.Name, thousands(x.Hours)))
		if x.Name != "SMART" && hoursMismatch(src[0].Hours, x.Hours) {
			bad = true
		}
	}
	if bad {
		row("Hours cross-check", col(cRed, "✗ mismatch – "+strings.Join(parts, " · ")))
	} else {
		row("Hours cross-check", col(cGreen, "✓ consistent")+" – "+strings.Join(parts, " · "))
	}
}

// looksLikeDriveSerial filters out placeholder serials of USB bridges
// (e.g. 012345678966 or all zeros).
func looksLikeDriveSerial(s string) bool {
	if len(s) < 6 {
		return false
	}
	digits, letters := 0, 0
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			digits++
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
			letters++
		}
	}
	return letters > 0 && digits > 0
}
