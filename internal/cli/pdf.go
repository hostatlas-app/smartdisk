// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/pdf"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// DefaultPDFName is smartdisk-report-<short host>-<date>.pdf with the host
// name reduced to safe characters.
func (a *App) DefaultPDFName(host string) string {
	host = unsafeName.ReplaceAllString(strings.Split(host, ".")[0], "-")
	return fmt.Sprintf("smartdisk-report-%s-%s.pdf", host, a.Now().Format("20060102-1504"))
}

func (a *App) cmdPDF(ctx context.Context, args []string) int {
	fs := a.newFlags("pdf", "Usage: smartdisk pdf [<disk>…] [-o file.pdf] [-usb] [-cloud]")
	outPath := fs.String("o", "", "output file (default: smartdisk-report-<host>-<date>.pdf)")
	withUSB := fs.Bool("usb", false, "read SMART of USB disks over USB (needs sudo and libusb; briefly ejects them)")
	withCloud := fs.Bool("cloud", false, "store each report in the HostAtlas SmartDisk Cloud and print its report ID in the PDF")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	disks, err := a.selectDisks(ctx, pos, true)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		return a.fail(err)
	}
	if *withUSB && !a.root() {
		a.errorln(a.paint(term.Yellow, "Note: -usb needs sudo – USB disks are reported without SMART data."))
		*withUSB = false
	}

	// The report is rendered with colors into a buffer and converted by the
	// PDF writer.
	var buf bytes.Buffer
	p := report.Printer{W: &buf, Style: term.Style{Color: true}}
	worst := health.Unknown
	var ids []string
	cloudFailed := false
	for _, d := range disks {
		a.errorf("Reading %s …\n", d.ID)
		s, serr := a.readDiskSMART(ctx, d, *withUSB)
		h := p.Report(report.Input{Disk: d, Data: s, Err: serr, USBNote: a.usbNote(d)})
		if *withCloud {
			if body, err := a.payload(d, s, nil); err != nil {
				p.Row("Cloud", p.Paint(term.Yellow, "not stored – "+err.Error()))
				p.Blank()
			} else if r, err := a.Cloud.Upload(ctx, body); err != nil {
				p.Row("Cloud", p.Paint(term.Red, "upload failed – "+err.Error()))
				p.Blank()
				cloudFailed = true
			} else {
				a.printCloudRows(p, r)
				ids = append(ids, r.ID)
				a.errorf("  stored as %s\n", r.ID)
			}
		}
		worst = max(worst, h.Level)
	}

	info := a.Sys.Info()
	path := *outPath
	if path == "" {
		path = a.DefaultPDFName(info.Hostname)
	}
	meta := []string{
		"Generated " + a.Now().Format("2006-01-02 15:04 MST") + " on " + info.Hostname,
		info.OS + " · " + info.Hardware,
		fmt.Sprintf("%d disk(s) · smartdisk %s", len(disks), a.Version),
	}
	if len(ids) > 0 {
		meta = append(meta, "Cloud report ID(s): "+strings.Join(ids, ", "))
	}
	doc := pdf.Document{
		Title: "Disk Health Report", Meta: meta, Body: buf.String(),
		Footer: "smartdisk " + a.Version + " · " + Copyright,
		Author: "HostAtlas Technologies LLC", Creator: "smartdisk " + a.Version, Created: a.Now(),
	}
	if err := os.WriteFile(path, pdf.Render(doc), 0o644); err != nil { //nolint:gosec // G306: a report meant to be shared
		a.errorln("Error writing PDF:", err)
		return 1
	}
	a.chownToSudoUser(path)
	abs, _ := filepath.Abs(path)
	a.println(a.paint(term.Green, "PDF saved: ") + abs)
	if cloudFailed {
		a.errorln(a.paint(term.Yellow, "Note: at least one cloud upload failed – see the PDF for details."))
		return 1
	}
	return ExitCode(worst)
}

// chownToSudoUser hands a file written under sudo to the invoking user.
func (a *App) chownToSudoUser(path string) {
	uid, gid := a.Getenv("SUDO_UID"), a.Getenv("SUDO_GID")
	if !a.root() || uid == "" {
		return
	}
	u, err1 := strconv.Atoi(uid)
	g, err2 := strconv.Atoi(gid)
	if err1 == nil && err2 == nil {
		_ = os.Chown(path, u, g)
	}
}
