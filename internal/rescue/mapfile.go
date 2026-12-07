// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package rescue

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Status is the state of a stretch of the disk, written with GNU ddrescue's
// mapfile characters so a rescue can be continued with either tool.
type Status byte

const (
	Untried Status = '?' // not read yet
	Failed  Status = '*' // a large read failed; its sectors are read one by one later
	Bad     Status = '-' // a single sector that could not be read
	Done    Status = '+' // rescued
)

// nonScraped is ddrescue's "trimmed, not scraped"; smartdisk reads it like Failed.
const nonScraped Status = '/'

func (s Status) valid() bool {
	switch s {
	case Untried, Failed, Bad, Done, nonScraped:
		return true
	}
	return false
}

// Area is a stretch of the disk with one status.
type Area struct {
	Pos, Size int64
	Status    Status
}

// End is the first byte after the area.
func (a Area) End() int64 { return a.Pos + a.Size }

// Map covers the disk [0, Size) with areas of one status each, sorted and
// without gaps; neighbors never share a status.
type Map struct {
	Size  int64
	Areas []Area
	// Where the rescue stands, for the mapfile header and ddrescue.
	Pos   int64
	Phase Phase
}

// NewMap is a map of an untouched disk.
func NewMap(size int64) *Map {
	return &Map{Size: size, Areas: []Area{{0, size, Untried}}}
}

// Set gives [pos, pos+size) a status.
func (m *Map) Set(pos, size int64, s Status) {
	end := min(pos+size, m.Size)
	pos = max(pos, 0)
	if end <= pos {
		return
	}
	out := make([]Area, 0, len(m.Areas)+2)
	for _, a := range m.Areas {
		if a.End() <= pos || a.Pos >= end { // untouched
			out = append(out, a)
			continue
		}
		if a.Pos < pos { // the part before
			out = append(out, Area{a.Pos, pos - a.Pos, a.Status})
		}
		if a.Pos <= pos { // the first area it touches: the new one goes here
			out = append(out, Area{pos, end - pos, s})
		}
		if a.End() > end { // the part after
			out = append(out, Area{end, a.End() - end, a.Status})
		}
	}
	m.Areas = merge(out)
}

// merge joins neighbors with the same status.
func merge(areas []Area) []Area {
	out := areas[:0]
	for _, a := range areas {
		if n := len(out); n > 0 && out[n-1].Status == a.Status && out[n-1].End() == a.Pos {
			out[n-1].Size += a.Size
			continue
		}
		out = append(out, a)
	}
	return out
}

// Total is the number of bytes with any of the given states.
func (m *Map) Total(states ...Status) int64 {
	var n int64
	for _, a := range m.Areas {
		for _, s := range states {
			if a.Status == s {
				n += a.Size
				break
			}
		}
	}
	return n
}

// Find returns the areas with any of the given states, in disk order.
func (m *Map) Find(states ...Status) []Area {
	var out []Area
	for _, a := range m.Areas {
		for _, s := range states {
			if a.Status == s {
				out = append(out, a)
				break
			}
		}
	}
	return out
}

// Overview summarizes the map in cells equal stretches of the disk, one
// character each: '-' holds an unreadable sector, '*' a damaged area still
// to be read sector by sector, '+' is rescued, '~' partly rescued and the
// rest not read yet, '?' not read yet. A cell shows the worst it holds.
func (m *Map) Overview(cells int) string {
	if cells <= 0 || m.Size <= 0 {
		return ""
	}
	out := make([]byte, cells)
	ai := 0
	for c := range cells {
		start := int64(c) * m.Size / int64(cells)
		end := int64(c+1) * m.Size / int64(cells)
		var done, untried, failed, bad bool
		for ai < len(m.Areas) && m.Areas[ai].End() <= start {
			ai++
		}
		for i := ai; i < len(m.Areas) && m.Areas[i].Pos < end; i++ {
			switch m.Areas[i].Status {
			case Done:
				done = true
			case Untried:
				untried = true
			case Failed, nonScraped:
				failed = true
			case Bad:
				bad = true
			}
		}
		switch {
		case bad:
			out[c] = '-'
		case failed:
			out[c] = '*'
		case done && untried:
			out[c] = '~'
		case done:
			out[c] = '+'
		default:
			out[c] = '?'
		}
	}
	return string(out)
}

// passStatus is ddrescue's "current_status" for a phase.
var passStatus = map[Phase]byte{PhaseCopy: '?', PhaseReverse: '?', PhaseScrape: '/', PhaseRetry: '-', PhaseFinished: '+'}

// Write writes the map in GNU ddrescue's mapfile format.
func (m *Map) Write(w io.Writer, version string) error {
	bw := bufio.NewWriter(w)
	fmt.Fprintf(bw, "# Mapfile. Created by smartdisk %s\n", version)
	fmt.Fprintf(bw, "# current_pos  current_status  current_pass\n")
	pass := max(int(m.Phase)+1, 1)
	fmt.Fprintf(bw, "0x%08X     %c               %d\n", m.Pos, passStatus[m.Phase], pass)
	fmt.Fprintf(bw, "#      pos        size  status\n")
	for _, a := range m.Areas {
		fmt.Fprintf(bw, "0x%08X  0x%08X  %c\n", a.Pos, a.Size, a.Status)
	}
	return bw.Flush()
}

// ReadMap reads a mapfile (smartdisk's or GNU ddrescue's) for a disk of
// the given size. Areas must cover the disk exactly.
func ReadMap(r io.Reader, size int64) (*Map, error) {
	m := &Map{Size: size}
	sc := bufio.NewScanner(r)
	header := true
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		f := strings.Fields(text)
		if header { // current_pos current_status [current_pass]
			if len(f) < 2 {
				return nil, fmt.Errorf("mapfile line %d: invalid status line", line)
			}
			pos, err := strconv.ParseInt(f[0], 0, 64)
			if err != nil || pos < 0 {
				return nil, fmt.Errorf("mapfile line %d: invalid position", line)
			}
			m.Pos = pos
			header = false
			continue
		}
		if len(f) != 3 || len(f[2]) != 1 {
			return nil, fmt.Errorf("mapfile line %d: expected \"pos size status\"", line)
		}
		pos, err1 := strconv.ParseInt(f[0], 0, 64)
		sz, err2 := strconv.ParseInt(f[1], 0, 64)
		s := Status(f[2][0])
		if err1 != nil || err2 != nil || sz <= 0 || !s.valid() {
			return nil, fmt.Errorf("mapfile line %d: invalid area", line)
		}
		if s == nonScraped {
			s = Failed
		}
		want := int64(0)
		if n := len(m.Areas); n > 0 {
			want = m.Areas[n-1].End()
		}
		if pos != want {
			return nil, fmt.Errorf("mapfile line %d: area at %#x, expected %#x", line, pos, want)
		}
		m.Areas = append(m.Areas, Area{pos, sz, s})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(m.Areas) == 0 {
		return nil, errors.New("mapfile has no areas")
	}
	if end := m.Areas[len(m.Areas)-1].End(); end != size {
		return nil, fmt.Errorf("mapfile covers %d bytes, the disk has %d – is it the map of another disk?", end, size)
	}
	m.Areas = merge(m.Areas)
	return m, nil
}
