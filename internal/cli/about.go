// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

func (a *App) cmdAbout(ctx context.Context) int {
	p := a.out()
	p.Header("smartdisk " + a.Version)
	p.Row("Version", a.VersionString())
	p.Row("Description", "Disk health check for "+a.osName()+" – SMART, read test, SMART over USB")
	p.Row("Copyright", Copyright)
	exe, _ := a.Executable()
	p.Row("Executable", exe)
	build := runtime.Version() + " · " + a.GOOS + "/" + a.GOARCH
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "CGO_ENABLED" && s.Value == "1" {
				build += " · cgo"
			}
		}
	}
	p.Row("Built with", build)

	info := a.Sys.Info()
	p.Blank()
	p.Header("System")
	p.Row("Operating system", info.OS)
	p.Row("Kernel", info.Kernel)
	p.Row("Hardware", info.Hardware)
	p.Row("Host name", info.Hostname)
	priv := "normal user"
	if a.root() {
		priv = "root"
		if u := a.Getenv("SUDO_USER"); u != "" {
			priv += " (via sudo from " + u + ")"
		}
	}
	p.Row("Running as", priv)

	p.Blank()
	p.Header("Components")
	for _, c := range a.Sys.Components(a.drivedb()) {
		mark := a.paint(term.Green, "●")
		if !c.OK {
			mark = a.paint(term.Dim, "○")
		}
		p.Row(c.Name, mark+" "+c.Status)
		if c.Detail != "" {
			a.printf("  %s%s\n", strings.Repeat(" ", report.LabelWidth+2), a.paint(term.Dim, c.Detail))
		}
	}

	p.Blank()
	p.Header("Disks")
	if disks, err := a.Sys.ListDisks(ctx); err != nil {
		p.Row("Error", err.Error())
	} else {
		p.DiskList(disks, false)
	}
	p.Blank()
	return 0
}
