// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

var useColor = os.Getenv("NO_COLOR") == "" && isTerminal(os.Stdout)

const (
	cReset  = "\033[0m"
	cBold   = "\033[1m"
	cDim    = "\033[2m"
	cRed    = "\033[31m"
	cGreen  = "\033[32m"
	cYellow = "\033[33m"
	cCyan   = "\033[36m"
)

func col(c, s string) string {
	if !useColor || c == "" {
		return s
	}
	return c + s + cReset
}

var ansiRe = regexp.MustCompile("\033\\[[0-9;]*m")

func visibleLen(s string) int { return utf8.RuneCountInString(ansiRe.ReplaceAllString(s, "")) }

func pad(s string, w int) string {
	if n := visibleLen(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

func padLeft(s string, w int) string {
	if n := visibleLen(s); n < w {
		return strings.Repeat(" ", w-n) + s
	}
	return s
}

// thousands formats an integer with comma thousands separators.
func thousands(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := fmt.Sprint(n)
	var b strings.Builder
	pre := len(s) % 3
	if pre > 0 {
		b.WriteString(s[:pre])
	}
	for i := pre; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// humanBytes uses decimal units, like drive vendors and CrystalDiskInfo.
func humanBytes(b float64) string {
	units := []string{"B", "KB", "MB", "GB", "TB", "PB"}
	i := 0
	for b >= 1000 && i < len(units)-1 {
		b /= 1000
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f B", b)
	}
	return fmt.Sprintf("%.1f %s", b, units[i])
}

func mbps(bytesPerSec float64) string { return fmt.Sprintf("%.0f MB/s", bytesPerSec/1e6) }

func fmtDur(d time.Duration) string {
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

func powerOnString(hours int64) string {
	days := float64(hours) / 24
	switch {
	case days >= 365:
		return fmt.Sprintf("%s h  (≈ %.1f years)", thousands(hours), days/365)
	case days >= 1:
		return fmt.Sprintf("%s h  (≈ %.0f days)", thousands(hours), days)
	}
	return fmt.Sprintf("%s h", thousands(hours))
}
