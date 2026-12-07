// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// linux reports whether smartdisk runs on Linux (GOOS); everything else is
// the macOS behavior.
func (a *App) linux() bool { return a.GOOS == "linux" }

// osName is the operating system's name for messages.
func (a *App) osName() string {
	if a.linux() {
		return "Linux"
	}
	return "macOS"
}

// rawAccessErr explains a refused open of the raw device: macOS protects
// raw disks behind Full Disk Access even for root, Linux behind root.
func (a *App) rawAccessErr(err error) error {
	if !errors.Is(err, os.ErrPermission) && !errors.Is(err, syscall.EPERM) {
		return err
	}
	if a.linux() {
		return fmt.Errorf("%w – raw access to disks needs root privileges (sudo)", err)
	}
	return fmt.Errorf("%w – macOS needs Full Disk Access for raw access to this disk", err)
}

// abortsInternal reports whether self-tests on internal drives can be
// aborted: Linux sends the ATA command, macOS offers no way to.
func (a *App) abortsInternal() bool { return a.linux() }

// nvmeSelfTestNote says why no self-test runs on an NVMe SSD.
func (a *App) nvmeSelfTestNote() string {
	if a.linux() {
		return "smartdisk cannot start self-tests on NVMe SSDs on Linux yet"
	}
	return "macOS does not let programs start self-tests on NVMe SSDs"
}

// usbRootReason is why SMART over USB needs root.
func (a *App) usbRootReason() string {
	if a.linux() {
		return "the kernel only passes ATA commands through for root"
	}
	return "the macOS driver is briefly detached"
}

// diskHelp is the end of the usage text: what <disk> looks like and where
// SMART data comes from.
func (a *App) diskHelp() (disks, smart string) {
	if a.linux() {
		return "<disk> can be sda, /dev/sda, nvme0n1 or a partition such as sda1.",
			"SMART data is read directly through the kernel (SG_IO, NVMe ioctl) – USB disks\n" +
				"included, no extra tools needed, but it needs root (sudo).\n" +
				"Optional: smartmontools for the drive database, exfatprogs and dosfstools for formatting."
	}
	return "<disk> can be disk4, /dev/disk4 or a partition such as disk4s2.",
		"SMART data is read directly through macOS (IOKit) – no extra tools needed.\n" +
			"Optional: libusb for USB disks, smartmontools for the drive database."
}
