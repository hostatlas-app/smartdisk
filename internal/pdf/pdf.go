// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package pdf renders smartdisk's ANSI-colored terminal report as an A4 PDF
// with a small, dependency-free writer (standard Type 1 fonts, WinAnsi).
//
// Section headers ("━━ title ━━━") become headings, colors and bold text are
// kept, long lines are wrapped and every page gets a footer with page numbers.
package pdf

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/term"
)

// Document is one PDF to render.
type Document struct {
	Title   string    // shown as "smartdisk · <Title>"
	Meta    []string  // lines under the title
	Footer  string    // left part of every page footer
	Author  string    // PDF metadata
	Creator string    // PDF metadata, e.g. "smartdisk v0.5.0"
	Created time.Time // PDF metadata
	Body    string    // ANSI-colored report text
}

type rgb struct{ r, g, b float64 }

var (
	colText   = rgb{0.13, 0.13, 0.13}
	colDim    = rgb{0.45, 0.45, 0.45}
	colRed    = rgb{0.78, 0.12, 0.12}
	colGreen  = rgb{0.08, 0.50, 0.22}
	colYellow = rgb{0.78, 0.47, 0.00}
	colAccent = rgb{0.00, 0.38, 0.55}
	colRule   = rgb{0.80, 0.84, 0.88}
)

type span struct {
	text  string
	color rgb
	bold  bool
}

type line struct {
	spans  []span
	header bool
}

func (l line) plain() string {
	var b strings.Builder
	for _, s := range l.spans {
		b.WriteString(s.text)
	}
	return b.String()
}

var sgrRe = regexp.MustCompile("\033\\[([0-9;]*)m")

// parseANSI converts colored text into styled lines. Styles may span line
// breaks (e.g. a dimmed multi-line hint), so state is carried across lines.
func parseANSI(s string) []line {
	var lines []line
	color, bold, dim := "", false, false
	for _, raw := range strings.Split(strings.TrimRight(s, "\n"), "\n") {
		if plain := term.StripANSI(raw); strings.HasPrefix(plain, "━━ ") {
			title := strings.TrimSpace(strings.Trim(plain, "━ "))
			lines = append(lines, line{header: true, spans: []span{{text: title, color: colAccent, bold: true}}})
			continue
		}
		var ln line
		emit := func(t string) {
			if t == "" {
				return
			}
			c := colText
			switch color {
			case "31":
				c = colRed
			case "32":
				c = colGreen
			case "33":
				c = colYellow
			case "36":
				c = colAccent
			}
			if dim && color == "" {
				c = colDim
			}
			ln.spans = append(ln.spans, span{t, c, bold})
		}
		pos := 0
		for _, m := range sgrRe.FindAllStringSubmatchIndex(raw, -1) {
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

// Page geometry (A4, points).
const (
	pageW, pageH   = 595.28, 841.89
	marginX        = 42.0
	marginTop      = 50.0
	marginBottom   = 56.0
	bodySize       = 8.0
	bodyLeading    = 10.6
	courierAdvance = 0.6 // Courier glyph width per point of font size
)

// winAnsi maps a rune to a WinAnsiEncoding byte (standard PDF fonts);
// symbols without a glyph get a close substitute, anything else "?".
func winAnsi(r rune) byte {
	switch {
	case r >= 0 && r < 0x80, r >= 0xA0 && r <= 0xFF:
		return byte(r) //nolint:gosec // G115: r is in 0..0xFF here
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
	case '✓':
		return 'v'
	case '✗':
		return 'x'
	case '€':
		return 0x80
	}
	return '?'
}

// escape encodes s as the content of a PDF literal string.
func escape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch c := winAnsi(r); {
		case c == '(' || c == ')' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20 || c >= 0x80:
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

type writer struct {
	pages []*bytes.Buffer
	cur   *bytes.Buffer
	y     float64
}

func (w *writer) newPage() {
	w.cur = &bytes.Buffer{}
	w.pages = append(w.pages, w.cur)
	w.y = pageH - marginTop
}

func (w *writer) ensure(h float64) {
	if w.y-h < marginBottom {
		w.newPage()
	}
}

// text draws s; fonts: F1 Courier, F2 Courier-Bold, F3 Helvetica, F4 Helvetica-Bold.
func (w *writer) text(x, y float64, font string, size float64, c rgb, s string) {
	fmt.Fprintf(w.cur, "BT /%s %.1f Tf %.3f %.3f %.3f rg %.2f %.2f Td (%s) Tj ET\n", font, size, c.r, c.g, c.b, x, y, escape(s))
}

func (w *writer) rule(x1, x2, y float64, c rgb, width float64) {
	fmt.Fprintf(w.cur, "%.3f %.3f %.3f RG %.2f w %.2f %.2f m %.2f %.2f l S\n", c.r, c.g, c.b, width, x1, y, x2, y)
}

// wrap splits a line into visual lines of at most cols runes; continuation
// lines keep the original indentation (at most a third of the width).
func wrap(l line, cols int) [][]span {
	plain := []rune(l.plain())
	if len(plain) <= cols {
		return [][]span{l.spans}
	}
	indent := min(len(plain)-len([]rune(strings.TrimLeft(string(plain), " "))), cols/3)
	var out [][]span
	var cur []span
	used := 0
	for _, sp := range l.spans {
		rs := []rune(sp.text)
		for len(rs) > 0 {
			if used >= cols {
				out = append(out, cur)
				cur = []span{{text: strings.Repeat(" ", indent)}}
				used = indent
				for len(rs) > 0 && rs[0] == ' ' { // no leading blanks after a break
					rs = rs[1:]
				}
				continue
			}
			n := min(cols-used, len(rs))
			cur = append(cur, span{string(rs[:n]), sp.color, sp.bold})
			used += n
			rs = rs[n:]
		}
	}
	return append(out, cur)
}

// Render produces the PDF file content.
func Render(doc Document) []byte {
	w := &writer{}
	w.newPage()
	right := pageW - marginX

	w.text(marginX, w.y-14, "F4", 18, colText, "smartdisk · "+doc.Title)
	w.y -= 30
	for _, m := range doc.Meta {
		w.text(marginX, w.y, "F3", 9, colDim, m)
		w.y -= 12
	}
	w.y -= 2
	w.rule(marginX, right, w.y, colAccent, 1.2)
	w.y -= 16

	charW := bodySize * courierAdvance
	cols := int((right - marginX) / charW)
	for i, l := range parseANSI(doc.Body) {
		switch {
		case l.header:
			w.ensure(40)
			if i > 0 {
				w.y -= 6
			}
			w.text(marginX, w.y, "F4", 11.5, colAccent, l.plain())
			w.y -= 5
			w.rule(marginX, right, w.y, colRule, 0.6)
			w.y -= bodyLeading + 2
		case strings.TrimSpace(l.plain()) == "":
			w.y -= bodyLeading * 0.6
		default:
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
	}

	for i, p := range w.pages {
		w.cur = p
		y := marginBottom - 26
		w.rule(marginX, right, y+10, colRule, 0.5)
		w.text(marginX, y, "F1", 7, colDim, doc.Footer)
		pg := fmt.Sprintf("Page %d of %d", i+1, len(w.pages))
		w.text(right-float64(len(pg))*7*courierAdvance, y, "F1", 7, colDim, pg)
	}
	return assemble(doc, w.pages)
}

// assemble writes the PDF objects and the cross-reference table.
func assemble(doc Document, pages []*bytes.Buffer) []byte {
	var b bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	b.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 8+2*i)
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), len(pages)))
	for _, f := range []string{"Courier", "Courier-Bold", "Helvetica", "Helvetica-Bold"} {
		obj("<< /Type /Font /Subtype /Type1 /BaseFont /" + f + " /Encoding /WinAnsiEncoding >>")
	}
	obj(fmt.Sprintf("<< /Title (%s) /Author (%s) /Creator (%s) /Producer (%s) /CreationDate (D:%s) >>",
		escape("smartdisk "+doc.Title), escape(doc.Author), escape(doc.Creator), escape(doc.Creator),
		doc.Created.UTC().Format("20060102150405")+"Z"))
	for i, p := range pages {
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
	return b.Bytes()
}
