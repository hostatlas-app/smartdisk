// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/disk"
)

// bootDisk puts a macOS installation and a data volume on disk12.
func bootDisk(h *harness) *harness {
	h.sys.volumes = map[string][]disk.Volume{"disk12": {
		{ID: "disk13s1", Name: "Work - Data", Roles: []string{"Data"}, Bytes: 5 << 30},
		{ID: "disk13s2", Name: "Preboot", Roles: []string{"Preboot"}},
		{ID: "disk13s4", Name: "Work", Roles: []string{"System"}, Bytes: 12 << 30},
		{ID: "disk13s8", Name: "Projects", Bytes: 7 << 30},
	}}
	return h
}

func TestImportantDisksNeedASecondYes(t *testing.T) {
	h := bootDisk(stickHarness(t, 8*MiB))
	h.expect(t, h.run("format", "disk12", "-confirm", "disk12"), 1, nil,
		[]string{"disk12 starts a Mac (macOS on “Work”) – add -important to erase it anyway"})
	h = bootDisk(stickHarness(t, 8*MiB))
	h.expect(t, h.run("format", "disk12", "-confirm", "disk12", "-important"), 0, []string{"Formatted"}, nil)

	h = stickHarness(t, 8*MiB)
	h.sys.volumes = map[string][]disk.Volume{"disk12": {{Name: "Time Machine", Backup: true, MountPoint: "/Volumes/Time Machine"}}}
	h.expect(t, h.run("capacity", "disk12", "-confirm", "disk12"), 1, nil,
		[]string{"disk12 holds Time Machine backups (“Time Machine”) – add -important"})
	if len(h.sys.formats) != 0 || h.sys.stick.data[0] != 0 {
		t.Error("touched an important disk")
	}
}

func TestAskingTwice(t *testing.T) {
	h := bootDisk(stickHarness(t, 8*MiB)).interactive("disk12\nWork\n")
	h.expect(t, h.run("format", "disk12"), 0, []string{
		"On it now:", "• Work - Data  (5.4 GB)", "• Work  (12.9 GB)", "• Projects", "Type disk12 to erase it:",
		"Careful: disk12 starts a Mac (macOS on “Work”).", "Type “Work” to erase it anyway:", "Formatted",
	}, nil)
	if strings.Contains(h.out(), "Preboot") {
		t.Error("macOS's own volumes are not listed")
	}
	h = bootDisk(stickHarness(t, 8*MiB)).interactive("disk12\nwork\n")
	h.expect(t, h.run("format", "disk12"), 0, []string{"Nothing was changed."}, nil)
	h = bootDisk(stickHarness(t, 8*MiB)).interactive("disk12\n")
	h.expect(t, h.run("capacity", "disk12"), 0, []string{"Nothing was changed."}, nil)
	if len(h.sys.formats) != 0 {
		t.Error("formatted without the second yes")
	}
}

func TestListShowsVolumes(t *testing.T) {
	h := bootDisk(newHarness(t))
	h.expect(t, h.run("list", "--json"), 0, nil, nil)
	var l api.DiskList
	if err := json.Unmarshal(h.stdout.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	var d12 api.Disk
	for _, d := range l.Disks {
		if d.ID == "disk12" {
			d12 = d
		}
		if d.Internal && len(d.Volumes) > 0 {
			t.Errorf("volumes listed for internal %s", d.ID)
		}
	}
	if !d12.Bootable || d12.TimeMachine || len(d12.Volumes) != 3 || d12.Volumes[1].Name != "Work" || !d12.Volumes[1].System {
		t.Errorf("%+v", d12)
	}
}
