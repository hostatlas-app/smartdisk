// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package sat

import (
	"errors"
	"fmt"
	"time"
)

// Handle is an opened USB device (libusb on macOS).
type Handle interface {
	Transport
	DetachKernelDriver(iface int) error
	AttachKernelDriver(iface int) error
	ClaimInterface(iface int) error
	ReleaseInterface(iface int) error
	SetAltSetting(iface, alt int) error
}

// Volumes unmounts and remounts the disk's file systems (diskutil on macOS).
type Volumes interface {
	Unmount(diskID string) error
	Mount(diskID string) error
}

// Session takes a USB disk away from the operating system, runs fn with a
// SAT device and always hands the disk back afterwards:
//
//  1. read the configuration descriptor and find the Bulk-Only interface,
//  2. unmount the disk's volumes,
//  3. detach the kernel driver, claim the interface and select its
//     Bulk-Only setting – macOS drives UAS-capable adapters in their UAS
//     setting, and Bulk-Only commands sent there hang the adapter,
//  4. run fn,
//  5. release the interface and re-attach the kernel driver (which remounts).
//
// Interrupt handling is the caller's job (cancel what fn is doing); Session
// itself never returns without step 5 once step 3 has started.
func Session(h Handle, vol Volumes, diskID string, logf func(string, ...any), fn func(*Device) error) error {
	cfg := make([]byte, DescriptorLimit)
	n, err := h.Control(0x80, 6, 0x0200, 0, cfg, 2*time.Second) // GET_DESCRIPTOR(CONFIGURATION 0)
	if err != nil {
		return fmt.Errorf("reading the USB configuration: %w", err)
	}
	iface, err := FindBOTInterface(cfg[:min(max(n, 0), len(cfg))])
	if err != nil {
		return err
	}

	logf("Ejecting %s …", diskID)
	if err := vol.Unmount(diskID); err != nil {
		return fmt.Errorf("eject failed (is the disk in use?): %w", err)
	}

	logf("Detaching the macOS driver …")
	if err := h.DetachKernelDriver(iface.Number); err != nil {
		mountErr := vol.Mount(diskID)
		return errors.Join(fmt.Errorf("cannot detach the driver: %w", err), mountErr)
	}
	defer func() {
		logf("Handing the disk back to macOS …")
		_ = h.ReleaseInterface(iface.Number)
		if err := h.AttachKernelDriver(iface.Number); err != nil {
			logf("Note: re-attaching the driver reported %v – re-plug the disk if it does not reappear", err)
		}
	}()
	if err := h.ClaimInterface(iface.Number); err != nil {
		return fmt.Errorf("cannot claim the USB interface: %w", err)
	}
	if iface.UAS {
		logf("Switching the adapter from UAS to Bulk-Only …")
	}
	if err := h.SetAltSetting(iface.Number, 0); err != nil {
		return fmt.Errorf("cannot switch the adapter to Bulk-Only: %w", err)
	}
	return fn(&Device{T: h, Iface: iface})
}
