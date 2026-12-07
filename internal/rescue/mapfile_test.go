// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package rescue

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func areas(m *Map) string {
	var b strings.Builder
	for _, a := range m.Areas {
		b.WriteString(string(rune(a.Status)))
		b.WriteString(":")
		b.WriteString(strings.Repeat(".", int(a.Size)))
		b.WriteString(" ")
	}
	return strings.TrimSpace(b.String())
}

func TestSetSplitsAndMerges(t *testing.T) {
	m := NewMap(10)
	m.Set(2, 3, Done)
	if got := areas(m); got != "?:.. +:... ?:....." {
		t.Fatalf("split: %s", got)
	}
	m.Set(5, 2, Done) // joins the neighbor
	if got := areas(m); got != "?:.. +:..... ?:..." {
		t.Fatalf("merge: %s", got)
	}
	m.Set(4, 1, Bad) // inside an area
	if got := areas(m); got != "?:.. +:.. -:. +:.. ?:..." {
		t.Fatalf("inside: %s", got)
	}
	m.Set(0, 10, Done) // across everything
	if got := areas(m); got != "+:.........." {
		t.Fatalf("all: %s", got)
	}
	m.Set(8, 5, Failed) // clipped at the end
	m.Set(-3, 4, Bad)   // clipped at the start
	m.Set(5, 0, Bad)    // empty: nothing
	if got := areas(m); got != "-:. +:....... *:.." {
		t.Fatalf("clipped: %s", got)
	}
	if m.Total(Done, Bad) != 8 || m.Total(Untried) != 0 {
		t.Errorf("totals %d %d", m.Total(Done, Bad), m.Total(Untried))
	}
	if f := m.Find(Bad, Failed); len(f) != 2 || f[0] != (Area{0, 1, Bad}) || f[1] != (Area{8, 2, Failed}) {
		t.Errorf("find %+v", f)
	}
}

func TestMapfileRoundTrip(t *testing.T) {
	m := NewMap(0x10000)
	m.Set(0, 0x4000, Done)
	m.Set(0x4000, 0x200, Bad)
	m.Set(0x8000, 0x1000, Failed)
	m.Pos, m.Phase = 0x8000, PhaseScrape
	var b bytes.Buffer
	if err := m.Write(&b, "v1.0"); err != nil {
		t.Fatal(err)
	}
	want := `# Mapfile. Created by smartdisk v1.0
# current_pos  current_status  current_pass
0x00008000     /               3
#      pos        size  status
0x00000000  0x00004000  +
0x00004000  0x00000200  -
0x00004200  0x00003E00  ?
0x00008000  0x00001000  *
0x00009000  0x00007000  ?
`
	if b.String() != want {
		t.Fatalf("mapfile:\n%s", b.String())
	}
	back, err := ReadMap(strings.NewReader(want), 0x10000)
	if err != nil {
		t.Fatal(err)
	}
	if areas(back) != areas(m) || back.Pos != 0x8000 {
		t.Errorf("read back %+v", back)
	}
}

// A mapfile written by GNU ddrescue 1.28.
func TestReadsDdrescueMapfiles(t *testing.T) {
	const ddrescue = `# Mapfile. Created by GNU ddrescue version 1.28
# Command line: ddrescue /dev/disk4 disk.img disk.map
# Start time:   2026-11-12 10:00:00
# Current time: 2026-11-12 10:05:00
# Copying non-tried blocks... Pass 1 (forwards)
# current_pos  current_status  current_pass
0x00100000     ?               1
#      pos        size  status
0x00000000  0x00080000  +
0x00080000  0x00010000  /
0x00090000  0x00070000  *
0x00100000  0x00100000  ?
`
	m, err := ReadMap(strings.NewReader(ddrescue), 0x200000)
	if err != nil {
		t.Fatal(err)
	}
	// "/" (trimmed, not scraped) is read sector by sector like "*".
	if len(m.Areas) != 3 || m.Areas[1] != (Area{0x80000, 0x80000, Failed}) || m.Pos != 0x100000 {
		t.Fatalf("map %+v", m)
	}
}

func TestReadMapRejectsBrokenFiles(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{"empty", "# nothing\n", "no areas"},
		{"status line", "0x0\n", "invalid status line"},
		{"position", "zz ?\n", "invalid position"},
		{"fields", "0x0 ?\n0x0 0x100\n", "expected"},
		{"status", "0x0 ?\n0x0 0x100 X\n", "invalid area"},
		{"size", "0x0 ?\n0x0 0x0 +\n", "invalid area"},
		{"gap", "0x0 ?\n0x0 0x80 +\n0x100 0x100 ?\n", "expected 0x80"},
		{"other disk", "0x0 ?\n0x0 0x100 +\n", "another disk"},
	} {
		_, err := ReadMap(strings.NewReader(tc.text), 0x200)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
	if _, err := ReadMap(failingReader{}, 0x200); err == nil {
		t.Error("read error not reported")
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestOverviewShowsTheWorstInEachCell(t *testing.T) {
	m := NewMap(1000)
	if got := m.Overview(4); got != "????" {
		t.Errorf("untouched %q", got)
	}
	m.Set(0, 250, Done)   // cell 0 rescued
	m.Set(250, 100, Done) // cell 1 partly
	m.Set(500, 250, Done) // cell 2 rescued but for a bad sector
	m.Set(600, 1, Bad)
	m.Set(800, 10, Failed) // cell 3 damaged, the rest untried
	if got := m.Overview(4); got != "+~-*" {
		t.Errorf("overview %q", got)
	}
	m.Set(810, 190, nonScraped)
	if got := m.Overview(4); got != "+~-*" {
		t.Errorf("non-scraped %q", got)
	}
	// Cells end exactly where the next begins, so every byte counts once.
	odd := NewMap(10)
	odd.Set(3, 1, Bad)
	if got := odd.Overview(3); got != "?-?" {
		t.Errorf("odd %q", got)
	}
	odd.Set(4, 6, Done)
	if got := odd.Overview(3); got != "?-+" {
		t.Errorf("odd rescued %q", got)
	}
	if NewMap(10).Overview(0) != "" || (&Map{}).Overview(4) != "" {
		t.Error("no cells or no disk should give no overview")
	}
}
