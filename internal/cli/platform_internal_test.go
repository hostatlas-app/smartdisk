// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestLinuxMessages(t *testing.T) {
	a := &App{GOOS: "linux"}
	if err := a.rawAccessErr(os.ErrPermission); !strings.Contains(err.Error(), "needs root privileges (sudo)") || !errors.Is(err, os.ErrPermission) {
		t.Errorf("%v", err)
	}
	other := errors.New("no such device")
	if err := a.rawAccessErr(other); !errors.Is(err, other) || err.Error() != other.Error() {
		t.Error("other errors are kept")
	}
	if !a.abortsInternal() || a.osName() != "Linux" || !strings.Contains(a.nvmeSelfTestNote(), "Linux") || !strings.Contains(a.usbRootReason(), "kernel") {
		t.Error("linux wording")
	}
	mac := &App{GOOS: "darwin"}
	if mac.abortsInternal() || mac.osName() != "macOS" || !strings.Contains(mac.usbRootReason(), "detached") {
		t.Error("macOS wording")
	}
}
