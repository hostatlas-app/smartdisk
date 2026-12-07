// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"errors"
	"strings"
	"testing"
)

func TestFormat(t *testing.T) {
	h := stickHarness(t, 8*MiB)
	h.expect(t, h.run("format", "disk12", "-confirm", "disk12"), 0, []string{`Formatted disk12 as exFAT “Untitled” (MBR).`}, []string{"Formatting disk12"})
	if strings.Join(h.sys.formats, ",") != "disk12 0" {
		t.Errorf("formats %v", h.sys.formats)
	}
	h = stickHarness(t, 8*MiB)
	h.expect(t, h.run("format", "disk12", "-fs", "apfs", "-name", "Backup", "-confirm", "disk12"), 0,
		[]string{`APFS “Backup” (GPT)`}, nil)
	if strings.Join(h.sys.formats, ",") != `disk12 0 apfs "Backup"` {
		t.Errorf("formats %v", h.sys.formats)
	}
	h = stickHarness(t, 8*MiB).interactive("disk12\n")
	h.expect(t, h.run("format", "disk12", "-fs", "fat32", "-name", "CAMERA"), 0,
		[]string{"Everything on disk12 · Elements 25A3 will be erased and formatted as MS-DOS (FAT32) “CAMERA” (MBR).", "Type disk12 to erase it:", "Formatted"}, nil)
	h = stickHarness(t, 8*MiB).interactive("no\n")
	h.expect(t, h.run("format", "disk12"), 0, []string{"Nothing was changed."}, nil)
	if len(h.sys.formats) != 0 {
		t.Error("formatted without a confirmation")
	}
}

func TestFormatRefusals(t *testing.T) {
	for _, c := range []struct {
		mod  func(h *harness)
		args []string
		code int
		err  string
	}{
		{nil, []string{"format"}, 2, "Usage: smartdisk format"},
		{nil, []string{"format", "disk12", "-x"}, 2, "Usage: smartdisk format"},
		{nil, []string{"format", "disk12", "-fs", "ntfs"}, 1, "unknown file system"},
		{nil, []string{"format", "disk12", "-fs", "fat32", "-name", "much too long"}, 1, "at most 11"},
		{nil, []string{"format", "disk9", "-confirm", "disk9"}, 1, "disk disk9 not found"},
		{nil, []string{"format", "disk0", "-confirm", "disk0"}, 1, "disk0 is an internal disk"},
		{nil, []string{"format", "disk12"}, 1, "formatting erases everything on disk12 – confirm it with -confirm disk12"},
		{func(h *harness) { h.sys.location.Disks = []string{"disk12"} }, nil, 1, "holds the running system"},
		{func(h *harness) { h.sys.formatErr = errors.New("diskutil: busy") }, nil, 1, "disk12 could not be formatted: diskutil: busy"},
	} {
		h := stickHarness(t, 8*MiB)
		if c.mod != nil {
			c.mod(h)
		}
		args := c.args
		if args == nil {
			args = []string{"format", "disk12", "-confirm", "disk12"}
		}
		h.expect(t, h.run(args...), c.code, nil, []string{c.err})
		if c.err != "disk12 could not be formatted: diskutil: busy" && len(h.sys.formats) != 0 {
			t.Errorf("%v: formatted", args)
		}
	}
}

func TestJSONFormat(t *testing.T) {
	h := stickHarness(t, 8*MiB)
	if code := h.run("format", "--json", "disk12", "-confirm", "disk12", "-fs", "hfs", "-name", "Mac Disk"); code != 0 {
		t.Fatalf("exit %d: %s", code, h.out())
	}
	ev := events(t, h)
	f := last(t, ev).Format
	if ev[0].Message != "Formatting disk12 as Mac OS Extended (Journaled) …" || f == nil || f.FileSystem != "hfs" ||
		f.Name != "Mac Disk" || f.Scheme != "GPT" || f.Label != "Mac OS Extended (Journaled)" {
		t.Errorf("%+v %+v", ev[0], f)
	}
	for _, c := range []struct {
		mod  func(h *harness)
		args []string
		code int
		err  string
	}{
		{nil, []string{"format", "--json"}, 2, "usage: smartdisk format --json"},
		{nil, []string{"format", "--json", "disk12", "-fs", "zfs"}, 2, "unknown file system"},
		{nil, []string{"format", "--json", "disk9", "-confirm", "disk9"}, 1, "disk9"},
		{nil, []string{"format", "--json", "disk12"}, 1, "-confirm disk12"},
		{func(h *harness) { h.sys.formatErr = errors.New("busy") }, nil, 1, "could not be formatted: busy"},
	} {
		h := stickHarness(t, 8*MiB)
		if c.mod != nil {
			c.mod(h)
		}
		args := c.args
		if args == nil {
			args = []string{"format", "--json", "disk12", "-confirm", "disk12"}
		}
		code := h.run(args...)
		if e := last(t, events(t, h)); code != c.code || e.Type != "error" || !strings.Contains(e.Error, c.err) {
			t.Errorf("%v: exit %d, %+v", args, code, e)
		}
	}
}
