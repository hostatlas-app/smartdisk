// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/driveid"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/smart"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

func (a *App) payload(d *disk.Disk, s *smart.Data, rt *cloud.ReadTest) ([]byte, error) {
	return cloud.BuildPayload(cloud.PayloadInput{
		Disk: d, Data: s, ReadTest: rt, Captured: a.Now(),
		Client: cloud.ClientInfo{Version: a.Version, OS: a.Sys.Info().OS, Arch: a.GOARCH},
	})
}

func uploadState(r *cloud.UploadResult) string {
	switch {
	case r.Limited:
		return "not stored again – daily limit for this drive reached"
	case r.Duplicate:
		return "already stored (identical data)"
	}
	return "stored"
}

// printCloudRows adds the cloud result to a disk report.
func (a *App) printCloudRows(p report.Printer, r *cloud.UploadResult) {
	if r.Limited {
		p.Row("Cloud", p.Paint(term.Yellow, "daily limit for this drive reached (2 per 24 h) – showing the latest stored report"))
	}
	p.Row("Cloud report ID", p.Paint(term.Bold+term.Cyan, r.ID))
	p.Row("Verify at", r.URL)
	if r.DriveID != "" {
		p.Row("Cloud drive ID", p.Paint(term.Bold+term.Cyan, r.DriveID))
		p.Row("Drive history", r.DriveURL)
	}
	if !r.Limited {
		p.Row("SHA-256", p.Paint(term.Dim, r.SHA256))
	}
	p.Row("Cloud history", fmt.Sprintf("%d report(s) for this drive, first on %s", r.Drive.Reports, datePart(r.Drive.FirstSeen)))
	for _, f := range r.Flags {
		p.Row("Cloud warning", p.Paint(term.Yellow, cloud.FlagText(f)))
	}
	p.Blank()
}

// datePart returns the date of an RFC 3339 timestamp.
func datePart(ts string) string { return strings.SplitN(ts, "T", 2)[0] }

func (a *App) cmdUpload(ctx context.Context, args []string) int {
	fs := a.newFlags("upload", "Usage: smartdisk upload [<disk>…] [-usb] [-y]\n       smartdisk upload -from <report.json> [-y]")
	viaUSB := fs.Bool("usb", false, "read SMART of USB disks over USB (needs sudo and libusb; briefly ejects them)")
	yes := fs.Bool("y", false, "upload without asking")
	from := fs.String("from", "", "upload a saved report file byte for byte instead of reading disks")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	type item struct {
		d    *disk.Disk
		s    *smart.Data
		body []byte
	}
	var items []item
	if *from != "" {
		if len(pos) > 0 || *viaUSB {
			fs.Usage()
			return 2
		}
		if body, e, ok := a.readErasure(*from); ok {
			return a.uploadErasure(ctx, body, e, *yes)
		}
		body, c, err := a.readCapture(*from)
		if err != nil {
			return a.fail(err)
		}
		items = append(items, item{c.Disk, c.Data, body})
	}
	if *viaUSB && !a.root() {
		a.errorln("-usb needs root privileges: sudo smartdisk upload -usb …")
		return 1
	}
	var disks []*disk.Disk
	if *from == "" {
		disks, err = a.selectDisks(ctx, pos, true)
		if errors.Is(err, errQuit) {
			return 0
		}
		if err != nil {
			return a.fail(err)
		}
	}
	for _, d := range disks {
		if d.USB != nil && !*viaUSB {
			a.errorf("%s: skipped – USB disk; reading its SMART data needs: sudo smartdisk upload -usb %s\n", d.ID, d.ID)
			continue
		}
		s, serr := a.readDiskSMART(ctx, d, *viaUSB)
		body, err := a.payload(d, s, nil)
		if err != nil {
			if serr != nil {
				err = serr
			}
			a.errorf("%s: skipped – %v\n", d.ID, err)
			continue
		}
		items = append(items, item{d, s, body})
	}
	if len(items) == 0 {
		return 1
	}

	if !*yes && a.Interactive {
		a.printf("\nThe following will be stored permanently in the HostAtlas SmartDisk Cloud (%s):\n", a.Cloud.BaseURL)
		for _, it := range items {
			a.printf("  • %s  serial %s  (%s)\n", title(it.d, it.s), it.s.SerialNumber, term.Bytes(float64(len(it.body))))
		}
		a.println(a.paint(term.Dim, "  Contents: drive identity, SMART values and the unmodified SMART data sectors,\n"+
			"  smartdisk and operating system version. No host name, user name or files."))
		if !a.ask("Upload? [y/N] ", false) {
			a.println("Nothing uploaded.")
			return 0
		}
	}

	failed := 0
	p := a.out()
	for _, it := range items {
		r, err := a.Cloud.Upload(ctx, it.body)
		a.println()
		p.Header(title(it.d, it.s))
		if err != nil {
			p.Row("Upload", a.paint(term.Red, err.Error()))
			failed++
			continue
		}
		p.Row("Upload", a.paint(term.Green, "● "+uploadState(r)))
		a.printCloudRows(p, r)
	}
	if failed > 0 {
		return 1
	}
	return 0
}

// uploadErasure stores an erasure certificate after asking (unless yes).
func (a *App) uploadErasure(ctx context.Context, body []byte, e *cloud.Erasure, yes bool) int {
	if !yes && a.Interactive {
		a.printf("\nThis erasure certificate will be stored permanently in the HostAtlas SmartDisk Cloud (%s):\n", a.Cloud.BaseURL)
		a.printf("  • %s  %s  (%s, %s)\n", e.Disk.Model, e.Disk.Serial, strings.ToUpper(e.Result), term.Bytes(float64(len(body))))
		a.println(a.paint(term.Dim, "  Anyone with its ID can see it; it is listed with the drive's reports. It holds the drive's\n"+
			"  identity and how SmartDisk erased and checked it – no host name, user name or files."))
		if !a.ask("Upload? [y/N] ", false) {
			a.println("Nothing uploaded.")
			return 0
		}
	}
	r, err := a.Cloud.UploadErasure(ctx, body)
	if err != nil {
		return a.cloudFail(err)
	}
	p := a.out()
	a.println()
	p.Header("Erasure certificate · " + e.Disk.Model)
	state := "stored"
	if r.Duplicate {
		state = "already stored (identical certificate)"
	}
	p.Row("Upload", a.paint(term.Green, "● "+state))
	p.Row("Certificate ID", p.Paint(term.Bold+term.Cyan, r.ID))
	p.Row("Verify at", r.URL)
	if r.DriveID != "" {
		p.Row("Cloud drive ID", p.Paint(term.Bold+term.Cyan, r.DriveID))
		p.Row("Drive history", r.DriveURL)
	}
	p.Row("SHA-256", p.Paint(term.Dim, r.SHA256))
	p.Blank()
	return 0
}

// title is "disk4 · model", or the model alone for a saved report.
func title(d *disk.Disk, s *smart.Data) string {
	if d.ID == "" {
		return s.ModelName
	}
	return d.ID + " · " + s.ModelName
}

// jsonUpload: `smartdisk upload --json -from <report.json>` – uploads a saved
// report byte for byte and returns where it is stored. JSON mode never asks,
// so it only uploads a file the caller already chose to share.
func (a *App) jsonUpload(ctx context.Context, args []string) int {
	fs := a.jsonFlags("upload")
	from := fs.String("from", "", "")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) > 0 || *from == "" {
		return a.docFail(errors.New("usage: smartdisk upload --json -from <report.json>"), 2)
	}
	if body, _, ok := a.readErasure(*from); ok {
		r, err := a.Cloud.UploadErasure(ctx, body)
		if err != nil {
			return a.docFail(err, 1)
		}
		state := "stored"
		if r.Duplicate {
			state = "duplicate"
		}
		_ = api.Write(a.Stdout, api.Upload{Schema: api.Schema, Kind: "erasure", ID: r.ID, URL: r.URL, DriveID: r.DriveID,
			DriveURL: r.DriveURL, SHA256: r.SHA256, State: state, Flags: []string{}, Warnings: []string{}})
		return 0
	}
	body, _, err := a.readCapture(*from)
	if err != nil {
		return a.docFail(err, 1)
	}
	r, err := a.Cloud.Upload(ctx, body)
	if err != nil {
		return a.docFail(err, 1)
	}
	out := api.Upload{Schema: api.Schema, Kind: "report", ID: r.ID, URL: r.URL, DriveID: r.DriveID, DriveURL: r.DriveURL,
		SHA256: r.SHA256, State: "stored", Reports: r.Drive.Reports, FirstSeen: r.Drive.FirstSeen,
		Flags: []string{}, Warnings: []string{}}
	switch {
	case r.Limited:
		out.State = "limited"
	case r.Duplicate:
		out.State = "duplicate"
	}
	for _, f := range r.Flags {
		out.Flags = append(out.Flags, f)
		out.Warnings = append(out.Warnings, cloud.FlagText(f))
	}
	_ = api.Write(a.Stdout, out)
	return 0
}

func (a *App) cmdLookup(ctx context.Context, args []string) int {
	switch {
	case len(args) == 1 && strings.HasPrefix(strings.ToUpper(args[0]), "HA-"):
		return a.lookupReport(ctx, args[0])
	case len(args) == 1 && strings.HasPrefix(strings.ToUpper(args[0]), "HD-"):
		h, err := a.Cloud.DriveByID(ctx, args[0])
		return a.printHistory(h, err)
	case len(args) == 2:
		h, err := a.Cloud.DriveByModelSerial(ctx, args[0], args[1])
		return a.printHistory(h, err)
	}
	a.errorln("Usage: smartdisk lookup <report-id>        (HA-XXXXX-XXXXX)\n" +
		"       smartdisk lookup <drive-id>         (HD-XXXXX-XXXXX)\n" +
		"       smartdisk lookup <model> <serial>   (quote the model if it contains spaces)")
	return 2
}

func (a *App) cloudFail(err error) int {
	var apiErr *cloud.APIError
	if errors.As(err, &apiErr) {
		a.errorln(err)
	} else {
		a.errorln("Error:", err)
	}
	return 1
}

func healthCode(h string) string {
	switch h {
	case "GOOD":
		return term.Green
	case "CAUTION":
		return term.Yellow
	case "BAD":
		return term.Red
	}
	return term.Dim
}

func num(v *int64, unit string) string {
	if v == nil {
		return ""
	}
	return term.Thousands(*v) + unit
}

func (a *App) printHistory(h *cloud.History, err error) int {
	if err != nil {
		return a.cloudFail(err)
	}
	p := a.out()
	p.Header(fmt.Sprintf("%s · %s · %d report(s)", h.DriveID, h.Model, h.Count))
	p.Row("Serial number", h.Serial)
	p.Row("Drive page", h.URL)
	a.println()
	n := func(v *int64) string {
		if v == nil {
			return "–"
		}
		return term.Thousands(*v)
	}
	a.println(a.paint(term.Bold, fmt.Sprintf("  %-11s %-15s %-9s %10s %8s %8s", "DATE", "REPORT", "HEALTH", "HOURS", "CYCLES", "REALLOC")))
	for _, r := range h.Reports {
		a.printf("  %-11s %-15s %s %10s %8s %8s\n", datePart(r.CreatedAt), r.ID,
			term.Pad(a.paint(healthCode(r.Health), r.Health), 9), n(r.PowerOnHours), n(r.PowerCycles), n(r.Reallocated))
		for _, f := range r.Flags {
			a.printf("  %s%s\n", strings.Repeat(" ", 28), a.paint(term.Yellow, "▲ "+cloud.FlagText(f)))
		}
	}
	return 0
}

func (a *App) lookupReport(ctx context.Context, id string) int {
	r, err := a.Cloud.GetReport(ctx, id)
	if err != nil {
		return a.cloudFail(err)
	}
	p := a.out()
	p.Header(r.ID + " · " + r.Drive.Model)
	p.Row("Health", a.paint(term.Bold+healthCode(r.Summary.Health), "● "+r.Summary.Health))
	for _, f := range r.Flags {
		p.Row("Cloud warning", a.paint(term.Yellow, cloud.FlagText(f)))
	}
	p.Row("Recorded", strings.Replace(strings.SplitN(r.CreatedAt, ".", 2)[0], "T", " ", 1)+" UTC")
	p.Row("Model", r.Drive.Model)
	p.Row("Serial number", r.Drive.Serial)
	p.Row("Drive ID", r.DriveID)
	p.Row("Firmware", r.Drive.Firmware)
	if r.Drive.CapacityBytes != nil {
		p.Row("Capacity", term.Bytes(float64(*r.Drive.CapacityBytes)))
	}
	p.Row("Power-on hours", num(r.Summary.PowerOnHours, " h"))
	p.Row("Power cycles", num(r.Summary.PowerCycles, ""))
	p.Row("Temperature", num(r.Summary.TemperatureC, " °C"))
	p.Row("Reallocated", num(r.Summary.Reallocated, ""))
	p.Row("Pending", num(r.Summary.Pending, ""))
	p.Row("Uncorrectable", num(r.Summary.Uncorrectable, ""))
	p.Row("Data source", r.Source)
	p.Row("SHA-256", a.paint(term.Dim, r.SHA256))
	p.Row("Page", r.Links.Page)
	p.Row("Drive page", r.Links.Drive)
	p.Row("Original data", r.Links.Raw)
	a.println()
	return 0
}

// askUpload explains the cloud and asks whether to upload (default: no).
func (a *App) askUpload(what, drive string) bool {
	if !a.Interactive || a.Getenv("SMARTDISK_NO_UPLOAD_PROMPT") != "" {
		return false
	}
	if drive == "" {
		drive = "its drive ID"
	}
	a.println(a.paint(term.Dim, "  The HostAtlas SmartDisk Cloud is an open database of disk checks. Your check is stored\n"+
		"  unmodified and gets its own report ID, which you can share – e.g. when selling the drive.\n"+
		"  All checks of this drive are kept together under "+drive+", so anyone can see how it has\n"+
		"  changed over time.\n"+
		"  Only drive data is sent – no host name, user name or files."))
	if !a.ask(a.paint(term.Bold, "Upload "+what+" to the HostAtlas SmartDisk Cloud? [y/N] "), false) {
		a.println()
		return false
	}
	return true
}

// uploadAndPrint uploads a check (optionally with a read test) and prints the result.
func (a *App) uploadAndPrint(ctx context.Context, d *disk.Disk, s *smart.Data, rt *cloud.ReadTest) {
	body, err := a.payload(d, s, rt)
	if err != nil {
		a.println(a.paint(term.Yellow, "  Not uploaded: "+err.Error()))
		a.println()
		return
	}
	r, err := a.Cloud.Upload(ctx, body)
	if err != nil {
		a.println(a.paint(term.Red, "  Upload failed: "+err.Error()))
		a.println()
		return
	}
	a.println()
	p := a.out()
	p.Row("Upload", a.paint(term.Green, "● "+uploadState(r)))
	a.printCloudRows(p, r)
}

// offerUpload asks after an interactive check whether to store the report.
func (a *App) offerUpload(ctx context.Context, d *disk.Disk, s *smart.Data) {
	if !s.HasSMART() {
		return
	}
	if a.askUpload("this check", driveid.ID(s.ModelName, s.SerialNumber)) {
		a.uploadAndPrint(ctx, d, s, nil)
	}
}

// offerTestUpload asks after a read test whether to upload it together with
// the drive's SMART data (read only after a yes – USB disks are ejected for it).
func (a *App) offerTestUpload(ctx context.Context, d *disk.Disk, rt *cloud.ReadTest) {
	if d.USB != nil && a.usbNote(d) != "" {
		return // no SMART data available, so no identity to store the test under
	}
	if !a.askUpload("this read test together with the drive's SMART data", "") {
		return
	}
	s, err := a.readDiskSMART(ctx, d, d.USB != nil)
	if !s.HasSMART() {
		msg := "no SMART data"
		if err != nil {
			msg = err.Error()
		}
		a.println(a.paint(term.Yellow, "  Not uploaded: "+msg))
		a.println()
		return
	}
	a.uploadAndPrint(ctx, d, s, rt)
}
