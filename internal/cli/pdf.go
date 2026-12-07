// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/pdf"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/smart"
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
	fs := a.newFlags("pdf", "Usage: smartdisk pdf [<disk>…] [-o file.pdf] [-usb] [-cloud]\n       smartdisk pdf -from <report.json> [-o file.pdf] [-cloud]")
	outPath := fs.String("o", "", "output file (default: smartdisk-report-<host>-<date>.pdf)")
	withUSB := fs.Bool("usb", false, "read SMART of USB disks over USB (needs sudo and libusb; briefly ejects them)")
	withCloud := fs.Bool("cloud", false, "store each report in the HostAtlas SmartDisk Cloud and print its report ID in the PDF")
	from := fs.String("from", "", "a saved report file (smartdisk info --json \"capture\") instead of reading disks")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	var items []pdfItem
	if *from != "" {
		if len(pos) > 0 || *withUSB {
			fs.Usage()
			return 2
		}
		if body, e, ok := a.readErasure(*from); ok {
			return a.writeErasurePDF(ctx, e, body, *outPath, *withCloud)
		}
		body, c, err := a.readCapture(*from)
		if err != nil {
			return a.fail(err)
		}
		items = append(items, pdfItem{d: c.Disk, s: c.Data, body: body})
	} else {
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
		for _, d := range disks {
			a.errorf("Reading %s …\n", d.ID)
			s, serr := a.readDiskSMART(ctx, d, *withUSB)
			items = append(items, pdfItem{d: d, s: s, err: serr})
		}
	}

	// The report is rendered with colors into a buffer and converted by the
	// PDF writer.
	var buf bytes.Buffer
	p := report.Printer{W: &buf, Style: term.Style{Color: true}}
	worst := health.Unknown
	var ids []string
	cloudFailed := false
	for _, it := range items {
		d, s := it.d, it.s
		note := ""
		if d.ID != "" {
			note = a.usbNote(d)
		}
		h := p.Report(report.Input{Disk: d, Data: s, Err: it.err, USBNote: note})
		if *withCloud {
			body, err := it.body, error(nil)
			if body == nil {
				body, err = a.payload(d, s, nil)
			}
			if err != nil {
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
		fmt.Sprintf("%d disk(s) · smartdisk %s", len(items), a.Version),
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

// pdfItem is one disk of a PDF: read now, or from a saved report (body).
type pdfItem struct {
	d    *disk.Disk
	s    *smart.Data
	err  error
	body []byte
}

// maxCapture bounds a report file (uploads are at most 512 KB).
const maxCapture = 4 << 20

// readErasure reads an erasure certificate, if the file is one.
func (a *App) readErasure(path string) ([]byte, *cloud.Erasure, bool) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: the user names the file
	if err != nil || len(b) > maxCapture || !cloud.IsErasure(b) {
		return nil, nil, false
	}
	e, err := cloud.ParseErasure(b)
	return b, e, err == nil
}

// writeErasurePDF renders a certificate; withCloud stores it first and
// prints its certificate ID in the PDF.
func (a *App) writeErasurePDF(ctx context.Context, e *cloud.Erasure, body []byte, path string, withCloud bool) int {
	var meta []string
	if withCloud {
		r, err := a.Cloud.UploadErasure(ctx, body)
		if err != nil {
			return a.cloudFail(err)
		}
		a.errorf("  stored as %s\n", r.ID)
		meta = append(meta, "Cloud certificate ID: "+r.ID+" · "+r.URL)
	}
	if path == "" {
		path = "smartdisk-erasure-" + a.Now().Format("20060102-1504") + ".pdf"
	}
	if err := os.WriteFile(path, a.erasurePDF(e, meta...), 0o644); err != nil { //nolint:gosec // G306: a certificate meant to be shared
		return a.fail(err)
	}
	a.chownToSudoUser(path)
	a.println(a.paint(term.Green, "PDF saved: ") + path)
	return 0
}

// readCapture reads a saved report file and decodes it.
func (a *App) readCapture(path string) ([]byte, *cloud.Capture, error) {
	f, err := os.Open(path) //nolint:gosec // G304: the user names the file
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	body, err := io.ReadAll(io.LimitReader(f, maxCapture+1))
	if err != nil {
		return nil, nil, err
	}
	if len(body) > maxCapture {
		return nil, nil, fmt.Errorf("%s: %w (larger than 4 MB)", path, cloud.ErrNotACapture)
	}
	c, err := cloud.ParseCapture(body, a.drivedb())
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return body, c, nil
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
