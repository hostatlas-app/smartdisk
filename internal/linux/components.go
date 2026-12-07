// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package linux

import (
	"fmt"
	"os"

	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/macos"
)

// Components lists what smartdisk uses on Linux for --info.
func Components(db *drivedb.DB, smartctl string, lookPath func(string) (string, error), version func(path string) string) []cli.Component {
	cs := []cli.Component{{Name: "Kernel SMART access", Status: "built in",
		Detail: "SATA, USB and NVMe through SG_IO and the NVMe ioctl – no extra software needed", OK: true}}

	if smartctl != "" {
		cs = append(cs, cli.Component{Name: "smartctl", Status: "installed", Detail: smartctl + "  " + macos.SmartctlVersion(version(smartctl)) + "  (fallback)", OK: true})
	} else {
		cs = append(cs, cli.Component{Name: "smartctl", Status: "not installed", Detail: "optional – package smartmontools"})
	}

	if db.Path != "" {
		detail := db.Path
		if f, err := os.Open(db.Path); err == nil {
			if v := macos.DrivedbVersion(f); v != "" {
				detail += "  (" + v + ")"
			}
			_ = f.Close() // read-only file
		}
		cs = append(cs, cli.Component{Name: "Drive database", Status: fmt.Sprintf("%d models", db.Models()), Detail: detail, OK: true})
	} else {
		cs = append(cs, cli.Component{Name: "Drive database", Status: "built-in table only", Detail: "optional – package smartmontools"})
	}

	for _, t := range []struct{ tool, pkg, use string }{
		{"mkfs.exfat", "exfatprogs", "formatting as exFAT"},
		{"mkfs.vfat", "dosfstools", "formatting as FAT32"},
		{"sfdisk", "util-linux", "formatting"},
	} {
		if p, err := lookPath(t.tool); err == nil {
			cs = append(cs, cli.Component{Name: t.tool, Status: "installed", Detail: p, OK: true})
		} else {
			cs = append(cs, cli.Component{Name: t.tool, Status: "not installed", Detail: "only needed for " + t.use + " – package " + t.pkg})
		}
	}
	return cs
}
