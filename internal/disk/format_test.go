// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package disk

import (
	"strings"
	"testing"
)

func TestFileSystems(t *testing.T) {
	for _, c := range []struct {
		in, diskutil, label, scheme string
	}{
		{"exfat", "ExFAT", "exFAT", "MBR"},
		{"APFS", "APFS", "APFS", "GPT"},
		{"hfs", "JHFS+", "Mac OS Extended (Journaled)", "GPT"},
		{"Fat32", "FAT32", "MS-DOS (FAT32)", "MBR"},
	} {
		f, err := ParseFileSystem(c.in)
		if err != nil || f.Diskutil() != c.diskutil || f.Label() != c.label || f.Scheme() != c.scheme {
			t.Errorf("%s: %v %q %q %q", c.in, err, f.Diskutil(), f.Label(), f.Scheme())
		}
	}
	if _, err := ParseFileSystem("ntfs"); err == nil || !strings.Contains(err.Error(), "exfat, apfs, hfs or fat32") {
		t.Errorf("ntfs: %v", err)
	}
}

func TestVolumeNames(t *testing.T) {
	for _, c := range []struct {
		fs   FileSystem
		name string
		err  string
	}{
		{ExFAT, "Untitled", ""},
		{ExFAT, "Fotos 2026 – 1", ""},
		{APFS, "Backup Disk für Sascha", ""},
		{FAT32, "CAMERA_01", ""},
		{ExFAT, "  ", "needs a name"},
		{ExFAT, "1234567890123456", "at most 15"},
		{FAT32, "TOOLONGNAME1", "at most 11"},
		{FAT32, "Café", "only use letters"},
		{FAT32, "A.B", "only use letters"},
		{APFS, "a/b", "not allowed"},
		{HFS, "a:b", "not allowed"},
		{APFS, "a\nb", "not allowed"},
		{APFS, "-rf", "not allowed"},
	} {
		err := c.fs.CheckName(c.name)
		if (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
			t.Errorf("%s %q: %v", c.fs, c.name, err)
		}
	}
}
