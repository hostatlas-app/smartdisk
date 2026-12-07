// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package pdf

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/term"
)

func doc(body string) Document {
	return Document{Title: "Disk Health Report", Meta: []string{"meta line"}, Footer: "smartdisk test · footer",
		Author: "HostAtlas Technologies LLC", Creator: "smartdisk v0.5.0", Created: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC), Body: body}
}

func TestParseANSI(t *testing.T) {
	lines := parseANSI("━━ disk0 · Test ━━━\n  " + term.Dim + "first\nsecond" + term.Reset + "\n  " +
		term.Bold + term.Green + "● GOOD" + term.Reset + " plain " + term.Red + "red" + term.Reset + term.Yellow + "y" + term.Cyan + "c")
	if !lines[0].header || lines[0].plain() != "disk0 · Test" {
		t.Fatalf("header: %+v", lines[0])
	}
	if lines[2].spans[0].color != colDim {
		t.Error("dim style must continue on the next line")
	}
	last := lines[3].spans
	if !last[1].bold || last[1].color != colGreen || last[2].color != colText || last[2].bold ||
		last[3].color != colRed || last[4].color != colYellow || last[5].color != colAccent {
		t.Errorf("styles: %+v", last)
	}
}

func TestWrap(t *testing.T) {
	l := line{spans: []span{{text: "    " + strings.Repeat("x", 30)}}}
	vis := wrap(l, 20)
	if len(vis) != 2 {
		t.Fatalf("got %d lines", len(vis))
	}
	if got := (line{spans: vis[1]}).plain(); !strings.HasPrefix(got, "    x") || len([]rune(got)) > 20 {
		t.Errorf("continuation %q", got)
	}
	if got := wrap(line{spans: []span{{text: "short"}}}, 20); len(got) != 1 {
		t.Error("short line must not wrap")
	}
	long := line{spans: []span{{text: strings.Repeat(" ", 40) + strings.Repeat("y", 40)}}}
	for _, v := range wrap(long, 30) {
		if n := len([]rune((line{spans: v}).plain())); n > 30 {
			t.Errorf("visual line of %d runes", n)
		}
	}
}

func TestEscapeAndEncoding(t *testing.T) {
	if got := escape("a(b)c\\ – °C ● ≈ ✓ ✗ € ☃"); got != `a\(b\)c\\ \226 \260C \225 ~ v x \200 ?` {
		t.Errorf("%q", got)
	}
}

func TestRenderStructure(t *testing.T) {
	var body strings.Builder
	body.WriteString("━━ disk0 · APPLE SSD ━━━\n")
	for i := 0; i < 180; i++ { // several pages
		body.WriteString("  line (with parens) – °C ● ≈ " + strconv.Itoa(i) + "\n")
		if i%40 == 0 {
			body.WriteString("\n━━ section " + strconv.Itoa(i) + " ━━━\n")
		}
	}
	b := Render(doc(body.String()))
	if !bytes.HasPrefix(b, []byte("%PDF-1.4")) || !bytes.HasSuffix(b, []byte("%%EOF\n")) {
		t.Fatal("missing header/trailer")
	}
	m := regexp.MustCompile(`/Count (\d+)`).FindSubmatch(b)
	if pages, _ := strconv.Atoi(string(m[1])); pages < 3 {
		t.Errorf("expected several pages, got %d", pages)
	}
	for _, want := range []string{"Page 1 of", "(smartdisk test \\267 footer)", "/CreationDate (D:20261111090000Z)",
		"/Creator (smartdisk v0.5.0)", `line \(with parens\) \226 \260C \225 ~`} {
		if !bytes.Contains(b, []byte(want)) {
			t.Errorf("missing %q", want)
		}
	}
	// Every xref offset must point at its "N 0 obj".
	start, _ := strconv.Atoi(string(regexp.MustCompile(`startxref\n(\d+)`).FindSubmatch(b)[1]))
	for i, off := range regexp.MustCompile(`(\d{10}) 00000 n`).FindAllSubmatch(b[start:], -1) {
		n, _ := strconv.Atoi(string(off[1]))
		if !bytes.HasPrefix(b[n:], []byte(strconv.Itoa(i+1)+" 0 obj")) {
			t.Fatalf("xref entry %d wrong", i+1)
		}
	}
	// Each stream's /Length matches its content.
	for _, s := range regexp.MustCompile(`(?s)<< /Length (\d+) >>\nstream\n(.*?)endstream`).FindAllSubmatch(b, -1) {
		if n, _ := strconv.Atoi(string(s[1])); n != len(s[2]) {
			t.Fatalf("stream length %d != %d", n, len(s[2]))
		}
	}
}

func TestRenderIsDeterministic(t *testing.T) {
	d := doc("━━ x ━━\n  a\n")
	if !bytes.Equal(Render(d), Render(d)) {
		t.Error("the same document must render to the same bytes")
	}
}

func FuzzRender(f *testing.F) {
	f.Add("━━ t ━━\n  \033[1m\033[31m● BAD\033[0m\n")
	f.Fuzz(func(t *testing.T, body string) {
		if b := Render(doc(body)); !bytes.HasSuffix(b, []byte("%%EOF\n")) {
			t.Fatal("incomplete PDF")
		}
	})
}
