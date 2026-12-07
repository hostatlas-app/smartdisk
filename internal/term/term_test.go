// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package term

import (
	"math"
	"os"
	"testing"
	"time"
)

func TestPaint(t *testing.T) {
	if got := (Style{}).Paint(Red, "x"); got != "x" {
		t.Errorf("no color: %q", got)
	}
	if got := (Style{Color: true}).Paint(Bold+Red, "x"); got != Bold+Red+"x"+Reset {
		t.Errorf("color: %q", got)
	}
	if got := (Style{Color: true}).Paint("", "x"); got != "x" {
		t.Errorf("empty code: %q", got)
	}
}

func TestDetect(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if Detect(f, func(string) string { return "" }).Color {
		t.Error("a regular file is not a terminal")
	}
	if IsTerminal(nil) {
		t.Error("nil file is not a terminal")
	}
}

func TestAlignment(t *testing.T) {
	colored := Bold + Red + "● GOOD" + Reset
	if VisibleLen(colored) != 6 {
		t.Errorf("VisibleLen = %d", VisibleLen(colored))
	}
	if got := StripANSI(colored); got != "● GOOD" {
		t.Errorf("StripANSI = %q", got)
	}
	if got := Pad(colored, 8); StripANSI(got) != "● GOOD  " {
		t.Errorf("Pad = %q", StripANSI(got))
	}
	if got := PadLeft("ab", 4); got != "  ab" {
		t.Errorf("PadLeft = %q", got)
	}
	if got := Pad("toolong", 3); got != "toolong" {
		t.Errorf("Pad must not truncate: %q", got)
	}
}

func TestThousands(t *testing.T) {
	for in, want := range map[int64]string{
		0: "0", 7: "7", 999: "999", 1000: "1,000", 12345: "12,345", 123456: "123,456",
		1234567: "1,234,567", -1234: "-1,234", 12000102973440: "12,000,102,973,440",
		math.MaxInt64: "9,223,372,036,854,775,807", math.MinInt64: "-9,223,372,036,854,775,808",
	} {
		if got := Thousands(in); got != want {
			t.Errorf("Thousands(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestBytes(t *testing.T) {
	for in, want := range map[float64]string{
		0: "0 B", 999: "999 B", 1000: "1.0 KB", 500277792768: "500.3 GB",
		12000138625024: "12.0 TB", 999_960_000: "1.0 GB", 1e18: "1.0 EB", 1e21: "1000.0 EB",
	} {
		if got := Bytes(in); got != want {
			t.Errorf("Bytes(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestDurationAndRates(t *testing.T) {
	for in, want := range map[time.Duration]string{
		-time.Second: "0:00 min", 32 * time.Second: "0:32 min", 61 * time.Minute: "1:01:00 h",
		17*time.Hour + 3*time.Minute + 9*time.Second: "17:03:09 h",
	} {
		if got := Duration(in); got != want {
			t.Errorf("Duration(%v) = %q, want %q", in, got, want)
		}
	}
	if got := MBps(166.4e6); got != "166 MB/s" {
		t.Errorf("MBps = %q", got)
	}
}

func TestPowerOn(t *testing.T) {
	for in, want := range map[int64]string{
		12: "12 h", 4505: "4,505 h  (≈ 188 days)", 18234: "18,234 h  (≈ 2.1 years)",
	} {
		if got := PowerOn(in); got != want {
			t.Errorf("PowerOn(%d) = %q, want %q", in, got, want)
		}
	}
}
