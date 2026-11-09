// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

// PDF export: the regular terminal report is rendered into a buffer (with
// ANSI colours), converted to coloured text runs and written with a small
// self-contained PDF writer (A4, standard Type 1 fonts, no dependencies).

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

func cmdPDF(args []string) int {
	fs := flag.NewFlagSet("pdf", flag.ContinueOnError)
	outPath := fs.String("o", "", "output file (default: smartdisk-report-<host>-<date>.pdf)")
	withUSB := fs.Bool("usb", false, "read SMART of USB disks over USB (needs sudo and libusb; briefly ejects them)")
	withCloud := fs.Bool("cloud", false, "store each report in the HostAtlas disk cloud and print its report ID in the PDF")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: smartdisk pdf [<disk>…] [-o file.pdf] [-usb] [-cloud]")
		fs.PrintDefaults()
	}
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	disks, err := selectDisks(pos, true)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	if *withCloud {
		if _, err := cloudURL(); err != nil {
			fmt.Fprintln(os.Stderr, "Error:", err)
			return 1
		}
	}
	if *withUSB && os.Geteuid() != 0 {
		fmt.Fprintln(os.Stderr, col(cYellow, "Note: -usb needs sudo – USB disks are reported without SMART data."))
		*withUSB = false
	}

	var buf bytes.Buffer
	prevOut, prevColor := out, useColor
	out, useColor = &buf, true
	worst := LevelUnknown
	var ids []string
	cloudFailed := false
	for _, d := range disks {
		fmt.Fprintf(os.Stderr, "Reading %s …\n", d.ID)
		s, serr := readDiskSMART(d, *withUSB)
		printReport(d, s, serr)
		if *withCloud {
			if body, err := buildPayload(d, s); err != nil {
				row("Cloud", col(cYellow, "not stored – "+err.Error()))
				fmt.Fprintln(out)
			} else if r, err := uploadReport(body); err != nil {
				row("Cloud", col(cRed, "upload failed – "+err.Error()))
				fmt.Fprintln(out)
				cloudFailed = true
			} else {
				printCloudRows(r)
				ids = append(ids, r.ID)
				fmt.Fprintf(os.Stderr, "  stored as %s\n", r.ID)
			}
		}
		if l := evaluate(s).Level; l > worst {
			worst = l
		}
	}
	out, useColor = prevOut, prevColor

	path := *outPath
	if path == "" {
		host, _ := os.Hostname()
		host = strings.Split(host, ".")[0]
		host = regexp.MustCompile(`[^A-Za-z0-9_-]+`).ReplaceAllString(host, "-")
		path = fmt.Sprintf("smartdisk-report-%s-%s.pdf", host, time.Now().Format("20060102-1504"))
	}
	host, _ := os.Hostname()
	meta := []string{
		"Generated " + time.Now().Format("2006-01-02 15:04 MST") + " on " + host,
		macOSVersion() + " · " + macModel(),
		fmt.Sprintf("%d disk(s) · smartdisk %s", len(disks), version),
	}
	if len(ids) > 0 {
		meta = append(meta, "Cloud report ID(s): "+strings.Join(ids, ", "))
	}
	if err := writePDF(path, "Disk Health Report", meta, parseANSI(buf.String())); err != nil {
		fmt.Fprintln(os.Stderr, "Error writing PDF:", err)
		return 1
	}
	// Under sudo, hand the file to the invoking user.
	if uid, gid := os.Getenv("SUDO_UID"), os.Getenv("SUDO_GID"); os.Geteuid() == 0 && uid != "" {
		u, _ := strconv.Atoi(uid)
		g, _ := strconv.Atoi(gid)
		os.Chown(path, u, g)
	}
	abs, _ := filepath.Abs(path)
	fmt.Println(col(cGreen, "PDF saved: ") + abs)
	if cloudFailed {
		fmt.Fprintln(os.Stderr, col(cYellow, "Note: at least one cloud upload failed – see the PDF for details."))
		return 1
	}
	return exitCode(worst)
}

// ---- ANSI → styled runs ----------------------------------------------------

type rgb struct{ r, g, b float64 }

var (
	pdfText   = rgb{0.13, 0.13, 0.13}
	pdfDim    = rgb{0.45, 0.45, 0.45}
	pdfRed    = rgb{0.78, 0.12, 0.12}
	pdfGreen  = rgb{0.08, 0.50, 0.22}
	pdfYellow = rgb{0.78, 0.47, 0.00}
	pdfAccent = rgb{0.00, 0.38, 0.55}
)

type pdfSpan struct {
	text  string
	color rgb
	bold  bool
}

type pdfLine struct {
	spans  []pdfSpan
	header bool
}

func (l pdfLine) plain() string {
	var b strings.Builder
	for _, s := range l.spans {
		b.WriteString(s.text)
	}
	return b.String()
}

var ansiSeqRe = regexp.MustCompile("\033\\[([0-9;]*)m")

func parseANSI(s string) []pdfLine {
	var lines []pdfLine
	// Styles can span several lines (e.g. a dimmed multi-line hint), so the
	// state is carried across line breaks.
	color, bold, dim := "", false, false
	for _, raw := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		plain := ansiRe.ReplaceAllString(raw, "")
		if strings.HasPrefix(plain, "━━ ") {
			title := strings.TrimSpace(strings.Trim(plain, "━ "))
			lines = append(lines, pdfLine{header: true, spans: []pdfSpan{{text: title, color: pdfAccent, bold: true}}})
			continue
		}
		var ln pdfLine
		emit := func(t string) {
			if t == "" {
				return
			}
			c := pdfText
			switch color {
			case "31":
				c = pdfRed
			case "32":
				c = pdfGreen
			case "33":
				c = pdfYellow
			case "36":
				c = pdfAccent
			}
			if dim && color == "" {
				c = pdfDim
			}
			ln.spans = append(ln.spans, pdfSpan{t, c, bold})
		}
		pos := 0
		for _, m := range ansiSeqRe.FindAllStringSubmatchIndex(raw, -1) {
			emit(raw[pos:m[0]])
			for _, code := range strings.Split(raw[m[2]:m[3]], ";") {
				switch code {
				case "", "0":
					color, bold, dim = "", false, false
				case "1":
					bold = true
				case "2":
					dim = true
				default:
					color = code
				}
			}
			pos = m[1]
		}
		emit(raw[pos:])
		lines = append(lines, ln)
	}
	return lines
}

// ---- minimal PDF writer ------------------------------------------------------

const (
	pageW, pageH   = 595.28, 841.89 // A4 in points
	marginX        = 42.0
	marginTop      = 50.0
	marginBottom   = 56.0
	bodySize       = 8.0
	bodyLeading    = 10.6
	courierAdvance = 0.6 // Courier glyph width per point of font size
)

// winAnsi maps a rune to a WinAnsiEncoding byte (standard PDF fonts).
func winAnsi(r rune) byte {
	switch {
	case r < 0x80:
		return byte(r)
	case r >= 0xA0 && r <= 0xFF:
		return byte(r)
	}
	switch r {
	case '–':
		return 0x96
	case '—':
		return 0x97
	case '…':
		return 0x85
	case '•', '●':
		return 0x95
	case '○':
		return 'o'
	case '▲':
		return 0xBB // »
	case '≈':
		return '~'
	case '━', '─':
		return '-'
	case '€':
		return 0x80
	}
	return '?'
}

func pdfEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		c := winAnsi(r)
		switch c {
		case '(', ')', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			if c < 0x20 || c >= 0x80 {
				fmt.Fprintf(&b, "\\%03o", c)
			} else {
				b.WriteByte(c)
			}
		}
	}
	return b.String()
}

type pdfWriter struct {
	pages []*bytes.Buffer
	cur   *bytes.Buffer
	y     float64
}

func (w *pdfWriter) newPage() {
	w.cur = &bytes.Buffer{}
	w.pages = append(w.pages, w.cur)
	w.y = pageH - marginTop
}

func (w *pdfWriter) ensure(h float64) {
	if w.cur == nil || w.y-h < marginBottom {
		w.newPage()
	}
}

// font: F1 Courier, F2 Courier-Bold, F3 Helvetica, F4 Helvetica-Bold
func (w *pdfWriter) text(x, y float64, font string, size float64, c rgb, s string) {
	fmt.Fprintf(w.cur, "BT /%s %.1f Tf %.3f %.3f %.3f rg %.2f %.2f Td (%s) Tj ET\n", font, size, c.r, c.g, c.b, x, y, pdfEscape(s))
}

func (w *pdfWriter) rule(x1, x2, y float64, c rgb, width float64) {
	fmt.Fprintf(w.cur, "%.3f %.3f %.3f RG %.2f w %.2f %.2f m %.2f %.2f l S\n", c.r, c.g, c.b, width, x1, y, x2, y)
}

// wrap splits a line into visual lines of at most cols runes; continuation
// lines are indented like the original.
func wrap(l pdfLine, cols int) [][]pdfSpan {
	plain := []rune(l.plain())
	if len(plain) <= cols {
		return [][]pdfSpan{l.spans}
	}
	indent := len(plain) - len([]rune(strings.TrimLeft(string(plain), " ")))
	if indent > cols/3 {
		indent = cols / 3
	}
	var out [][]pdfSpan
	var cur []pdfSpan
	used := 0
	for _, sp := range l.spans {
		rs := []rune(sp.text)
		for len(rs) > 0 {
			room := cols - used
			if room <= 0 {
				out = append(out, cur)
				cur = []pdfSpan{{text: strings.Repeat(" ", indent)}}
				used = indent
				room = cols - used
				for len(rs) > 0 && rs[0] == ' ' { // no leading blanks after a break
					rs = rs[1:]
				}
				continue
			}
			n := min(room, len(rs))
			cur = append(cur, pdfSpan{string(rs[:n]), sp.color, sp.bold})
			used += n
			rs = rs[n:]
		}
	}
	return append(out, cur)
}

func writePDF(path, title string, meta []string, lines []pdfLine) error {
	w := &pdfWriter{}
	w.newPage()
	right := pageW - marginX

	// Title block.
	w.text(marginX, w.y-14, "F4", 18, pdfText, "smartdisk · "+title)
	w.y -= 30
	for _, m := range meta {
		w.text(marginX, w.y, "F3", 9, pdfDim, m)
		w.y -= 12
	}
	w.y -= 2
	w.rule(marginX, right, w.y, pdfAccent, 1.2)
	w.y -= 16

	charW := bodySize * courierAdvance
	cols := int((right - marginX) / charW)
	for i, l := range lines {
		if l.header {
			w.ensure(40)
			if i > 0 {
				w.y -= 6
			}
			w.text(marginX, w.y, "F4", 11.5, pdfAccent, l.plain())
			w.y -= 5
			w.rule(marginX, right, w.y, rgb{0.80, 0.84, 0.88}, 0.6)
			w.y -= bodyLeading + 2
			continue
		}
		if strings.TrimSpace(l.plain()) == "" {
			w.y -= bodyLeading * 0.6
			continue
		}
		for _, vis := range wrap(l, cols) {
			w.ensure(bodyLeading)
			col := 0
			for _, sp := range vis {
				font := "F1"
				if sp.bold {
					font = "F2"
				}
				if strings.TrimSpace(sp.text) != "" {
					w.text(marginX+float64(col)*charW, w.y, font, bodySize, sp.color, sp.text)
				}
				col += len([]rune(sp.text))
			}
			w.y -= bodyLeading
		}
	}

	// Footer on every page.
	footer := "smartdisk " + version + " · " + copyright
	for i, p := range w.pages {
		w.cur = p
		y := marginBottom - 26
		w.rule(marginX, right, y+10, rgb{0.80, 0.84, 0.88}, 0.5)
		w.text(marginX, y, "F1", 7, pdfDim, footer)
		pg := fmt.Sprintf("Page %d of %d", i+1, len(w.pages))
		w.text(right-float64(len(pg))*7*courierAdvance, y, "F1", 7, pdfDim, pg)
	}

	// Assemble objects.
	var b bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	n := len(w.pages)
	var kids []string
	for i := 0; i < n; i++ {
		kids = append(kids, fmt.Sprintf("%d 0 R", 8+2*i))
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n))
	for _, f := range []string{"Courier", "Courier-Bold", "Helvetica", "Helvetica-Bold"} {
		obj("<< /Type /Font /Subtype /Type1 /BaseFont /" + f + " /Encoding /WinAnsiEncoding >>")
	}
	now := time.Now().Format("20060102150405")
	obj(fmt.Sprintf("<< /Title (%s) /Author (%s) /Creator (smartdisk %s) /Producer (smartdisk %s) /CreationDate (D:%s) >>",
		pdfEscape("smartdisk "+title), pdfEscape("HostAtlas Technologies LLC"), version, version, now))
	for i, p := range w.pages {
		obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.2f %.2f] /Contents %d 0 R "+
			"/Resources << /Font << /F1 3 0 R /F2 4 0 R /F3 5 0 R /F4 6 0 R >> >> >>", pageW, pageH, 9+2*i))
		obj(fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", p.Len(), p.String()))
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R /Info 7 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return os.WriteFile(path, b.Bytes(), 0o644)
}
