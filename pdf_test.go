// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestParseANSICarriesStyle(t *testing.T) {
	lines := parseANSI("━━ disk0 · Test ━━━\n  \033[2mfirst\nsecond\033[0m\n  \033[1m\033[32m● GOOD\033[0m plain")
	if !lines[0].header || lines[0].plain() != "disk0 · Test" {
		t.Fatalf("header: %+v", lines[0])
	}
	if lines[2].spans[0].color != pdfDim {
		t.Errorf("dim style should continue on the next line: %+v", lines[2].spans)
	}
	last := lines[3].spans
	if !last[1].bold || last[1].color != pdfGreen || last[2].color != pdfText || last[2].bold {
		t.Errorf("styles: %+v", last)
	}
}

func TestWrapIndentsContinuation(t *testing.T) {
	l := pdfLine{spans: []pdfSpan{{text: "    " + strings.Repeat("x", 30)}}}
	vis := wrap(l, 20)
	if len(vis) != 2 {
		t.Fatalf("got %d lines", len(vis))
	}
	if got := (pdfLine{spans: vis[1]}).plain(); !strings.HasPrefix(got, "    x") || len([]rune(got)) > 20 {
		t.Errorf("continuation %q", got)
	}
}

func TestWritePDFStructure(t *testing.T) {
	var lines []pdfLine
	for i := 0; i < 180; i++ { // enough for several pages
		lines = append(lines, pdfLine{spans: []pdfSpan{{text: "line (with parens) – °C ● ≈", color: pdfText}}})
	}
	path := filepath.Join(t.TempDir(), "r.pdf")
	if err := writePDF(path, "Test", []string{"meta"}, lines); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if !bytes.HasPrefix(b, []byte("%PDF-1.4")) || !bytes.HasSuffix(b, []byte("%%EOF\n")) {
		t.Fatal("missing header/trailer")
	}
	if !regexp.MustCompile(`/Count [3-9]`).Match(b) {
		t.Error("expected several pages")
	}
	if !bytes.Contains(b, []byte(`line \(with parens\) \226 \260C \225 ~`)) {
		t.Error("text not escaped/encoded as expected")
	}
	// Every xref offset must point at its "N 0 obj".
	m := regexp.MustCompile(`startxref\n(\d+)`).FindSubmatch(b)
	start, _ := strconv.Atoi(string(m[1]))
	xref := string(b[start:])
	for i, off := range regexp.MustCompile(`(\d{10}) 00000 n`).FindAllStringSubmatch(xref, -1) {
		want := []byte(strconv.Itoa(i+1) + " 0 obj")
		if n, _ := strconv.Atoi(off[1]); !bytes.HasPrefix(b[n:], want) {
			t.Fatalf("xref entry %d wrong", i+1)
		}
	}
}
