// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package ata

import (
	"encoding/binary"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// summaryErrorLog builds a summary error log with an UNC read error at
// lba (28-bit) in slot newest, preceded by a FLUSH CACHE in the same entry.
func summaryErrorLog(count, newest int, lba uint32, hours uint16) []byte {
	b := make([]byte, SectorSize)
	b[0] = 1
	b[1] = byte(newest)
	binary.LittleEndian.PutUint16(b[452:], uint16(count))
	e := b[2+(newest-1)*summaryEntrySize:]
	// Commands 0–1 (oldest first): FLUSH CACHE EXT, then READ DMA EXT at lba.
	e[7] = 0xEA
	binary.LittleEndian.PutUint32(e[8:], 1000)
	c := e[12:]
	c[2], c[3], c[4], c[5], c[6], c[7] = 8, byte(lba), byte(lba>>8), byte(lba>>16), 0xE0|byte(lba>>24&0x0F), 0x25
	binary.LittleEndian.PutUint32(c[8:], 1234)
	x := e[60:]
	x[1], x[2], x[3], x[4], x[5], x[6], x[7] = 0x40, 8, byte(lba), byte(lba>>8), byte(lba>>16), 0xE0|byte(lba>>24&0x0F), 0x51
	x[27] = 0x03 // active or idle
	binary.LittleEndian.PutUint16(x[28:], hours)
	fixChecksum(b)
	return b
}

func TestSummaryErrorLog(t *testing.T) {
	b := summaryErrorLog(119, 3, 0x0ABCDEF1, 4711)
	// An older entry in slot 2: ABRT of IDENTIFY DEVICE.
	e := b[2+1*summaryEntrySize:]
	e[7] = 0xEC
	e[60+1], e[60+7] = 0x04, 0x51
	binary.LittleEndian.PutUint16(e[60+28:], 4000)
	fixChecksum(b)

	got := ParseSummaryErrorLog(b)
	if got.Count != 119 || len(got.Table) != 2 {
		t.Fatalf("count %d, %d entries, want 119 and 2", got.Count, len(got.Table))
	}
	n := got.Table[0]
	if n.ErrorNumber != 119 || n.LifetimeHours != 4711 {
		t.Errorf("newest: number %d at %d h", n.ErrorNumber, n.LifetimeHours)
	}
	if r := n.CompletionRegisters; r.Error != 0x40 || r.Status != 0x51 || r.LBA != 0x0ABCDEF1 || r.Count != 8 {
		t.Errorf("registers %+v", r)
	}
	if want := "Error: UNC at LBA = 0x0abcdef1 = 180150001 (drive active or idle)"; n.ErrorDescription != want {
		t.Errorf("description %q, want %q", n.ErrorDescription, want)
	}
	if len(n.PreviousCommands) != 2 {
		t.Fatalf("%d commands, want 2", len(n.PreviousCommands))
	}
	if c := n.PreviousCommands[1]; c.CommandName != "READ DMA EXT" || c.Registers.LBA != 0x0ABCDEF1 || c.PowerupMilliseconds != 1234 {
		t.Errorf("failing command %+v", c)
	}
	if c := n.PreviousCommands[0]; c.CommandName != "FLUSH CACHE EXT" {
		t.Errorf("previous command %q", c.CommandName)
	}
	if o := got.Table[1]; o.ErrorNumber != 118 || o.ErrorDescription != "Error: ABRT" || o.PreviousCommands[0].CommandName != "IDENTIFY DEVICE" {
		t.Errorf("older entry %+v", o)
	}
}

func TestSummaryErrorLogEmptyOrInvalid(t *testing.T) {
	empty := make([]byte, SectorSize)
	empty[0] = 1
	fixChecksum(empty)
	// An empty log is still a log the drive returned.
	if got := ParseSummaryErrorLog(empty); got.Count != 0 || got.Table != nil || !got.Read() {
		t.Errorf("empty log: %+v", got)
	}
	// Some drives leave the version byte 0; a valid checksum still counts.
	empty[0] = 0
	fixChecksum(empty)
	if got := ParseSummaryErrorLog(empty); !got.Read() {
		t.Errorf("empty log without version: %+v", got)
	}
	bad := summaryErrorLog(5, 1, 100, 1)
	bad[511]++
	if got := ParseSummaryErrorLog(bad); got.Count != 0 || got.Table != nil || got.Read() {
		t.Errorf("bad checksum: %+v", got)
	}
	if got := ParseSummaryErrorLog(nil); got.Table != nil || got.Read() {
		t.Errorf("nil: %+v", got)
	}
	ext := make([]byte, SectorSize)
	ext[0] = 1
	fixChecksum(ext)
	if got := ParseExtErrorLog(ext); got.Count != 0 || got.Table != nil || !got.Read() {
		t.Errorf("empty extended log: %+v", got)
	}
}

// extEntry fills one extended error entry: WRITE FPDMA QUEUED at lba
// failing with UNC|IDNF.
func extEntry(e []byte, lba uint64, hours uint16) {
	c := e[18:]             // second command slot; the first stays empty
	c[3], c[4] = 0x00, 0x01 // count 256
	c[5], c[6], c[7], c[8], c[9], c[10] = byte(lba), byte(lba>>24), byte(lba>>8), byte(lba>>32), byte(lba>>16), byte(lba>>40)
	c[11], c[12] = 0x40, 0x61
	binary.LittleEndian.PutUint32(c[14:], 99)
	x := e[90:]
	x[1] = 0x50
	x[4], x[5], x[6], x[7], x[8], x[9] = byte(lba), byte(lba>>24), byte(lba>>8), byte(lba>>32), byte(lba>>16), byte(lba>>40)
	x[11] = 0x41
	binary.LittleEndian.PutUint16(x[32:], hours)
}

func TestExtErrorLogWrapsAcrossPages(t *testing.T) {
	b := make([]byte, 2*SectorSize)
	p0, p1 := b[:SectorSize], b[SectorSize:]
	p0[0], p1[0] = 1, 1
	binary.LittleEndian.PutUint16(p0[500:], 9)
	binary.LittleEndian.PutUint16(p0[2:], 2) // newest is slot 2; slot 8 (page 1) is older
	extEntry(p0[4+1*extEntrySize:], 0x123456789A, 300)
	extEntry(p0[4:], 0x10, 200)
	extEntry(p1[4+3*extEntrySize:], 0x20, 100)
	fixChecksum(p0)
	fixChecksum(p1)

	got := ParseExtErrorLog(b)
	if got.Count != 9 || len(got.Table) != 3 {
		t.Fatalf("count %d, %d entries, want 9 and 3", got.Count, len(got.Table))
	}
	hours := []int64{got.Table[0].LifetimeHours, got.Table[1].LifetimeHours, got.Table[2].LifetimeHours}
	if hours[0] != 300 || hours[1] != 200 || hours[2] != 100 {
		t.Errorf("order by hours %v, want 300 200 100", hours)
	}
	if got.Table[0].ErrorNumber != 9 || got.Table[1].ErrorNumber != 8 || got.Table[2].ErrorNumber != 7 {
		t.Errorf("numbers %d %d %d", got.Table[0].ErrorNumber, got.Table[1].ErrorNumber, got.Table[2].ErrorNumber)
	}
	n := got.Table[0]
	if n.CompletionRegisters.LBA != 0x123456789A || n.CompletionRegisters.Status != 0x41 {
		t.Errorf("registers %+v", n.CompletionRegisters)
	}
	if want := "Error: UNC, IDNF at LBA = 0x123456789a = 78187493530"; n.ErrorDescription != want {
		t.Errorf("description %q, want %q", n.ErrorDescription, want)
	}
	if len(n.PreviousCommands) != 1 {
		t.Fatalf("%d commands, want 1", len(n.PreviousCommands))
	}
	c := n.PreviousCommands[0]
	if c.CommandName != "WRITE FPDMA QUEUED" || c.Registers.LBA != 0x123456789A || c.Registers.Count != 256 || c.PowerupMilliseconds != 99 {
		t.Errorf("command %+v", c)
	}

	// A second page with a bad checksum is ignored; page 0 alone still decodes.
	p1[511]++
	if got := ParseExtErrorLog(b); len(got.Table) != 2 {
		t.Errorf("bad page 1: %d entries, want 2", len(got.Table))
	}
}

func TestCommandNames(t *testing.T) {
	for _, tc := range []struct {
		cmd, feat int
		want      string
	}{
		{0x60, 0, "READ FPDMA QUEUED"},
		{0xB0, 0xD5, "SMART READ LOG"},
		{0xB0, 0x99, "SMART"},
		{0x7E, 0, "command 0x7e"},
	} {
		if got := CommandName(smart.CommandRegisters{Command: tc.cmd, Features: tc.feat}); got != tc.want {
			t.Errorf("command 0x%02x/0x%02x: %q, want %q", tc.cmd, tc.feat, got, tc.want)
		}
	}
}
