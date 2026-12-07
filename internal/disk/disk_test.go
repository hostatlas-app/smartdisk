// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package disk

import "testing"

func TestNormalizeID(t *testing.T) {
	for in, want := range map[string]string{
		"disk4": "disk4", "/dev/disk4": "disk4", "/dev/rdisk4s2": "disk4s2", "rdisk12": "disk12", "disk0s1s3": "disk0s1s3",
		"sda": "sda", "/dev/sdb1": "sdb1", "nvme0n1": "nvme0n1", "/dev/nvme1n1p3": "nvme1n1p3", "mmcblk0p1": "mmcblk0p1", "vda": "vda", "xvdb2": "xvdb2",
	} {
		if got, err := NormalizeID(in); err != nil || got != want {
			t.Errorf("%q → %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "disk", "sd", "disk4x", "/dev/disk4/../x", "Disk4", "disk-1", "nvme0", "nvme0n1q2", "sda1b", "loop0", "dm-0"} {
		if _, err := NormalizeID(bad); err == nil || IsID(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestWholeDisk(t *testing.T) {
	for in, want := range map[string]string{"disk4": "disk4", "disk4s2": "disk4", "disk12s1s3": "disk12", "x": "x",
		"sda": "sda", "sdab12": "sdab", "nvme0n1": "nvme0n1", "nvme0n1p2": "nvme0n1", "mmcblk0p1": "mmcblk0", "mmcblk0": "mmcblk0", "vda3": "vda"} {
		if got := WholeDisk(in); got != want {
			t.Errorf("WholeDisk(%q) = %q", in, got)
		}
	}
}

func TestKindAndLocation(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		ss   *bool
		want string
	}{{nil, "–"}, {&yes, "SSD"}, {&no, "HDD"}} {
		if got := (&Disk{SolidState: c.ss}).Kind(); got != c.want {
			t.Errorf("Kind = %q", got)
		}
	}
	if (&Disk{Internal: true}).Location() != "internal" || (&Disk{}).Location() != "external" {
		t.Error("Location")
	}
}

func TestUSB(t *testing.T) {
	for speed, want := range map[int]string{0: "USB 1 (1.5 Mbit/s)", 1: "USB 1 (12 Mbit/s)", 2: "USB 2 (480 Mbit/s)",
		3: "USB 3 (5 Gbit/s)", 4: "USB 3 (10 Gbit/s)", 5: "USB 3 (20 Gbit/s)", 9: "USB (speed code 9)"} {
		if got := (&USB{Speed: speed}).SpeedString(); got != want {
			t.Errorf("speed %d: %q", speed, got)
		}
	}
	for serial, want := range map[string]string{
		"35514736354D3746": "5QG65M7F", // WD: hex-encoded drive serial
		"WD-WX12A3456789":  "WD-WX12A3456789",
		"012345678966":     "", // Realtek placeholder
		"000000000":        "",
		"ABC":              "",
		"4142434445464748": "", // decodes to letters only: not a serial
	} {
		if got := (&USB{Serial: serial}).DriveSerial(); got != want {
			t.Errorf("DriveSerial(%q) = %q, want %q", serial, got, want)
		}
	}
}
