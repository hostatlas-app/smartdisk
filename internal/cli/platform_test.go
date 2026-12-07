// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"os"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/smart"
)

// onLinux runs the harness as the Linux build.
func (h *harness) onLinux() *harness {
	h.app.GOOS = "linux"
	return h
}

func TestLinuxUsage(t *testing.T) {
	h := newHarness(t).onLinux()
	h.expect(t, h.run("help"), 0, nil, []string{"disk health check for Linux", "sda, /dev/sda, nvme0n1", "through the kernel (SG_IO, NVMe ioctl)"})
}

func TestLinuxSelfTest(t *testing.T) {
	base := elementsData(t)
	// Linux aborts a self-test on an internal drive with the ATA command.
	h := newHarness(t).onLinux()
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil)}
	h.expect(t, h.run("selftest", "-abort", "disk1"), 0, []string{"Self-test aborted."}, nil)
	if len(h.sys.started) != 1 || h.sys.started[0] != "disk1:127" {
		t.Errorf("started %v", h.sys.started)
	}
	// Ctrl-C aborts it too.
	h = newHarness(t).onLinux()
	h.sys.reads["disk1"] = []*smart.Data{withSelfTest(base, 0, nil, nil)}
	h.expect(t, h.runCancelled("selftest", "disk1"), 130, []string{"Stopped – the self-test was aborted."}, nil)

	h = newHarness(t).onLinux()
	h.expect(t, h.run("selftest", "disk0"), 1, nil, []string{"smartdisk cannot start self-tests on NVMe SSDs on Linux yet"})

	h = newHarness(t).onLinux()
	if code := h.run("selftest", "--json", "-abort", "disk1"); code != 0 {
		t.Errorf("json abort exit %d", code)
	}
}

func TestLinuxRawAccess(t *testing.T) {
	h := newHarness(t).onLinux().root()
	h.sys.rawErr = os.ErrPermission
	h.expect(t, h.run("bench", "disk1"), 1, nil, []string{"raw access to disks needs root privileges"})
}

func TestLinuxInstall(t *testing.T) {
	h := newHarness(t).onLinux()
	h.expect(t, h.run("install"), 0, []string{"sudo apt install smartmontools exfatprogs dosfstools", "SMART over USB needs nothing extra"}, nil)
	if len(h.runs) != 0 {
		t.Errorf("ran %v", h.runs)
	}
}

func TestLinuxSystemDisk(t *testing.T) {
	// "/" is writable on Linux: the benchmark writes its test file there.
	h := benchable(newHarness(t).root().onLinux(), 256*MiB)
	h.sys.volumes["disk0"] = []disk.Volume{{Name: "/", MountPoint: "/", Roles: []string{"System"}}}
	h.run("bench", "disk0", "-seconds", "1")
	if !strings.Contains(h.out(), "test file on “/”") {
		t.Errorf("no write tests on the system disk:\n%s", h.out())
	}
	// Erasing it needs -important, with Linux wording.
	h = bootDisk(stickHarness(t, 8*MiB)).onLinux()
	h.expect(t, h.run("format", "disk12", "-confirm", "disk12"), 1, nil,
		[]string{"disk12 holds the Linux system (“Work”) – add -important to erase it anyway"})
}
