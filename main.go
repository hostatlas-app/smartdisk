// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// smartdisk – quick disk health check for macOS and Linux
// (CrystalDiskInfo-style).
//
// On macOS SMART data is read natively through IOKit, disk discovery and
// USB details come from diskutil and ioreg, and USB disks are read with SAT
// pass-through via libusb (loaded at runtime). On Linux disks come from
// sysfs and SMART data – USB disks included – through the kernel's SG_IO
// and NVMe ioctls. smartctl is an optional fallback on both. This file only
// wires the real system (platform_<os>.go) into internal/cli.
package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/cli"
	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/term"
	"github.com/hostatlas-app/smartdisk/internal/update"
)

// Set by the release build (-ldflags "-X main.version=… -X main.commit=… -X main.date=…").
var (
	version = "dev"
	commit  = ""
	date    = ""
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := newApp().Main(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

func newApp() *cli.App {
	db := func() *drivedb.DB { return drivedb.Load(drivedb.DefaultPaths) }
	ua := "smartdisk/" + version
	return &cli.App{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Style:           term.Detect(os.Stdout, os.Getenv),
		Interactive:     term.IsTerminal(os.Stdin) && term.IsTerminal(os.Stdout),
		StderrTTY:       term.IsTerminal(os.Stderr),
		Prog:            os.Args[0],
		Euid:            os.Geteuid(),
		Getenv:          os.Getenv,
		Executable:      os.Executable,
		Now:             time.Now,
		Sys:             newSystem(db),
		DB:              db,
		Cloud:           cloud.New(os.Getenv("SMARTDISK_CLOUD_URL"), ua),
		Update:          update.New(os.Getenv("SMARTDISK_BASE_URL"), ua, runtime.GOOS+"/"+runtime.GOARCH),
		UpdateStatePath: update.StatePath(),
		Run: func(name string, args ...string) error {
			cmd := exec.CommandContext(context.Background(), name, args...) // attached to the terminal; Ctrl-C reaches it directly
			cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
			return cmd.Run()
		},
		Output: func(name string, args ...string) ([]byte, error) {
			return exec.CommandContext(context.Background(), name, args...).Output()
		},
		Version: version, Commit: commit, Date: date,
		GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
	}
}
