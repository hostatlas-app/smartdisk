// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package term formats terminal output: ANSI colors, alignment that ignores
// escape sequences, and human-readable numbers, sizes and durations.
package term

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ANSI SGR codes used by smartdisk.
const (
	Reset  = "\033[0m"
	Bold   = "\033[1m"
	Dim    = "\033[2m"
	Red    = "\033[31m"
	Green  = "\033[32m"
	Yellow = "\033[33m"
	Cyan   = "\033[36m"
)

// Style decides whether text is colored. The zero value prints plain text.
type Style struct {
	Color bool
}

// Paint wraps text in an ANSI code (several codes may be concatenated) when
// color is enabled.
func (s Style) Paint(code, text string) string {
	if !s.Color || code == "" {
		return text
	}
	return code + text + Reset
}

// IsTerminal reports whether f is a character device (an interactive terminal).
func IsTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// Detect returns the style for output to f, honoring NO_COLOR
// (https://no-color.org): color only on a terminal and when NO_COLOR is unset.
func Detect(f *os.File, getenv func(string) string) Style {
	return Style{Color: getenv("NO_COLOR") == "" && IsTerminal(f)}
}

var ansiRe = regexp.MustCompile("\033\\[[0-9;]*m")

// StripANSI removes SGR escape sequences.
func StripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

// VisibleLen is the number of runes that are actually displayed.
func VisibleLen(s string) int { return utf8.RuneCountInString(StripANSI(s)) }

// Pad appends spaces up to a visible width of w.
func Pad(s string, w int) string {
	if n := VisibleLen(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

// PadLeft prepends spaces up to a visible width of w.
func PadLeft(s string, w int) string {
	if n := VisibleLen(s); n < w {
		return strings.Repeat(" ", w-n) + s
	}
	return s
}

// Thousands formats an integer with comma thousands separators.
func Thousands(n int64) string {
	neg := n < 0
	u := uint64(n) //nolint:gosec // G115: two's-complement magnitude, also correct for MinInt64
	if neg {
		u = -u // two's complement: correct even for math.MinInt64
	}
	s := strconv.FormatUint(u, 10)
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	pre := len(s) % 3
	if pre == 0 {
		pre = 3
	}
	b.WriteString(s[:pre])
	for i := pre; i < len(s); i += 3 {
		b.WriteByte(',')
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// Bytes formats a size with decimal units, as drive vendors and
// CrystalDiskInfo do (1 TB = 10¹² bytes).
func Bytes(b float64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB", "EB"}
	i := 0
	for b >= 999.95 && i < len(units)-1 {
		b /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f B", b)
	}
	return fmt.Sprintf("%.1f %s", b, units[i])
}

// MBps formats a transfer rate given in bytes per second.
func MBps(bytesPerSec float64) string { return fmt.Sprintf("%.0f MB/s", bytesPerSec/1e6) }

// Duration formats d as "m:ss min" or "h:mm:ss h"; negative values count as 0.
func Duration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d h", h, m, s)
	}
	return fmt.Sprintf("%d:%02d min", m, s)
}

// PowerOn formats power-on hours with an approximate number of days or years.
func PowerOn(hours int64) string {
	days := float64(hours) / 24
	switch {
	case days >= 365:
		return fmt.Sprintf("%s h  (≈ %.1f years)", Thousands(hours), days/365)
	case days >= 1:
		return fmt.Sprintf("%s h  (≈ %.0f days)", Thousands(hours), days)
	}
	return fmt.Sprintf("%s h", Thousands(hours))
}
