// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package disk

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// FileSystem is what a disk can be formatted as.
type FileSystem string

// The file systems smartdisk formats with.
const (
	ExFAT FileSystem = "exfat" // Mac and Windows, any file size – the default for sticks and cards
	APFS  FileSystem = "apfs"  // Mac only
	HFS   FileSystem = "hfs"   // Mac OS Extended (Journaled), older Macs
	FAT32 FileSystem = "fat32" // everything, files up to 4 GB
)

// FileSystems lists them in menu order.
var FileSystems = []FileSystem{ExFAT, APFS, HFS, FAT32}

// ParseFileSystem accepts the names above.
func ParseFileSystem(s string) (FileSystem, error) {
	for _, f := range FileSystems {
		if strings.EqualFold(s, string(f)) {
			return f, nil
		}
	}
	return "", fmt.Errorf("unknown file system %q – use exfat, apfs, hfs or fat32", s)
}

// Diskutil is the name diskutil knows it by.
func (f FileSystem) Diskutil() string {
	return map[FileSystem]string{ExFAT: "ExFAT", APFS: "APFS", HFS: "JHFS+", FAT32: "FAT32"}[f]
}

// Label is the name people know it by.
func (f FileSystem) Label() string {
	return map[FileSystem]string{ExFAT: "exFAT", APFS: "APFS", HFS: "Mac OS Extended (Journaled)", FAT32: "MS-DOS (FAT32)"}[f]
}

// Scheme is the partition scheme that goes with it: GUID for the Mac file
// systems, MBR for the ones other devices read.
func (f FileSystem) Scheme() string {
	if f == APFS || f == HFS {
		return "GPT"
	}
	return "MBR"
}

// maxName is the longest volume name the file system holds (in characters).
func (f FileSystem) maxName() int {
	return map[FileSystem]int{ExFAT: 15, APFS: 63, HFS: 63, FAT32: 11}[f]
}

// CheckName refuses a volume name the file system cannot hold, or that a
// command line or path could misread.
func (f FileSystem) CheckName(name string) error {
	n := utf8.RuneCountInString(name)
	switch {
	case strings.TrimSpace(name) == "":
		return fmt.Errorf("the volume needs a name")
	case n > f.maxName():
		return fmt.Errorf("%s names have at most %d characters", f.Label(), f.maxName())
	case strings.ContainsAny(name, "/:\\"), strings.IndexFunc(name, unicode.IsControl) >= 0, strings.HasPrefix(name, "-"):
		return fmt.Errorf("the name %q contains a character that is not allowed", name)
	case f == FAT32 && strings.IndexFunc(name, func(r rune) bool { return r > unicode.MaxASCII || strings.ContainsRune(`"*+,.;<=>?[]|`, r) }) >= 0:
		return fmt.Errorf("MS-DOS (FAT32) names may only use letters, digits, spaces and _ - ! # $ %% & ' ( ) @ ^ { } ~")
	}
	return nil
}

// FormatSpec is how a disk is formatted: one volume over its first Size
// bytes (0 = the whole disk).
type FormatSpec struct {
	FS   FileSystem
	Name string
	Size int64
}
