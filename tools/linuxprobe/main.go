// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

//go:build linux

// Command linuxprobe prints what the Linux platform layer sees: disks,
// their volumes and on which disks some directories lie. Read-only – it is
// for checking internal/linux on a real machine (TESTING.md).
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/linux"
)

func main() {
	ctx := context.Background()
	s := linux.NewSystem(func() *drivedb.DB { return drivedb.New("") })
	disks, err := s.ListDisks(ctx)
	if err != nil {
		fmt.Println("list:", err)
		os.Exit(1)
	}
	for _, d := range disks {
		fmt.Printf("%s %+v\n", d.ID, *d)
		vols, err := s.DiskVolumes(ctx, d.ID)
		if err != nil {
			fmt.Println("  volumes:", err)
		}
		for _, v := range vols {
			fmt.Printf("  %+v\n", v)
		}
	}
	for _, dir := range append([]string{"/", "/tmp", "/boot", "/boot/efi", "/proc"}, os.Args[1:]...) {
		loc, err := s.Location(ctx, dir)
		fmt.Printf("location %s: %+v %v\n", dir, loc, err)
	}
}
