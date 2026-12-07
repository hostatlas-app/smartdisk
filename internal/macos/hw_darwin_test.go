// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/sat"
)

// Hardware tests touch the real system read-only. They run only with
// SMARTDISK_HW=1 (see TESTING.md); nothing is detached or written.
func requireHW(t *testing.T) {
	t.Helper()
	if os.Getenv("SMARTDISK_HW") != "1" {
		t.Skip("set SMARTDISK_HW=1 to run hardware tests")
	}
}

func TestCgoGuards(t *testing.T) {
	if err := StartNativeSelfTest("disk0", ata.SelfTestAbort); err == nil {
		t.Error("abort accepted on the native path")
	}
	if _, err := OpenUSB(nil); err == nil {
		t.Error("OpenUSB(nil) accepted")
	}
	if ms(0) != 1 || ms(1500*time.Millisecond) != 1500 {
		t.Error("ms conversion")
	}
	if usbErr("x", 0) != nil {
		t.Error("success reported as error")
	}
	if _, err := ReadNative("disk999"); !errors.Is(err, ErrNoNativeSMART) {
		t.Errorf("missing disk: %v", err)
	}
	if err := StartNativeSelfTest("disk999", ata.SelfTestShort); !errors.Is(err, ErrNoNativeSMART) {
		t.Errorf("missing disk: %v", err)
	}
}

func TestHWNativeInternalDisk(t *testing.T) {
	requireHW(t)
	disks, err := NewDisks().List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range disks {
		if !d.Internal {
			continue
		}
		res, err := ReadNative(d.ID)
		if err != nil {
			t.Fatalf("%s: %v", d.ID, err)
		}
		data, err := DecodeNative(res, drivedb.Load(drivedb.DefaultPaths))
		if err != nil || !data.HasSMART() || data.ModelName == "" {
			t.Fatalf("%s: %+v, %v", d.ID, data, err)
		}
		t.Logf("%s: %s, %d h", d.ID, data.ModelName, data.PowerOnTime.Hours)
		if res.NVMe {
			if err := StartNativeSelfTest(d.ID, ata.SelfTestShort); err == nil {
				t.Error("NVMe self-test start must be refused")
			}
		}
		return
	}
	t.Skip("no internal disk")
}

func TestHWUSBDescriptor(t *testing.T) {
	requireHW(t)
	disks, err := NewDisks().List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	db := drivedb.Load(drivedb.DefaultPaths)
	tested := 0
	for _, d := range disks {
		if d.USB == nil {
			continue
		}
		h, err := OpenUSB(d.USB)
		if errors.Is(err, ErrNoLibusb) {
			t.Skip(err)
		}
		if err != nil {
			t.Errorf("%s: %v", d.ID, err)
			continue
		}
		cfg := make([]byte, sat.DescriptorLimit)
		n, err := h.Control(0x80, 6, 0x0200, 0, cfg, 2*time.Second)
		h.Close()
		if err != nil {
			t.Errorf("%s: %v", d.ID, err)
			continue
		}
		iface, err := sat.FindBOTInterface(cfg[:n])
		t.Logf("%s (%04x:%04x, %s): %+v %v – %s", d.ID, d.USB.VendorID, d.USB.ProductID, d.USB.Product, iface, err, sat.Unsupported(d.USB, db))
		if err != nil && !errors.Is(err, sat.ErrUASOnly) {
			t.Errorf("%s: %v", d.ID, err)
		}
		tested++
	}
	if tested == 0 {
		t.Skip("no USB disk")
	}
}

func TestLocationOfTheSystemVolume(t *testing.T) {
	requireHW(t)
	s := NewSystem(func() *drivedb.DB { return drivedb.New("") })
	loc, err := s.Location(context.Background(), os.TempDir())
	if err != nil || len(loc.Disks) == 0 || loc.Free <= 0 {
		t.Fatalf("location %+v, %v", loc, err)
	}
	t.Logf("%s is on %v, %d bytes free", os.TempDir(), loc.Disks, loc.Free)
	if _, err := s.Location(context.Background(), "/nonexistent-dir"); err == nil {
		t.Error("missing folder accepted")
	}
	if _, ok := s.Volumes().(Volumes); !ok {
		t.Error("Volumes is not diskutil")
	}
}
