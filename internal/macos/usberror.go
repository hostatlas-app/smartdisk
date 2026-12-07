// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hostatlas-app/smartdisk/internal/sat"
)

// LibusbPaths are the places libusb-1.0 is looked for (Homebrew, MacPorts).
var LibusbPaths = []string{
	"/opt/homebrew/lib/libusb-1.0.0.dylib",
	"/usr/local/lib/libusb-1.0.0.dylib",
	"/opt/local/lib/libusb-1.0.0.dylib",
}

// LibusbCandidates lists where libusb is looked for. First comes the copy
// inside the macOS app (SmartDisk.app/Contents/Frameworks, next to the
// engine in Contents/Helpers): it is signed with the app, which is the only
// kind of library the hardened, root-run engine may load. Then the Homebrew
// and MacPorts locations used by the command-line tool.
func LibusbCandidates(exe string) []string {
	var out []string
	if exe != "" {
		out = append(out, filepath.Join(filepath.Dir(exe), "..", "Frameworks", "libusb-1.0.0.dylib"))
	}
	return append(out, LibusbPaths...)
}

// engineExecutable is the running binary with symlinks resolved, or "".
func engineExecutable() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		return real
	}
	return exe
}

// ErrNoLibusb means libusb is not installed.
var ErrNoLibusb = errors.New("libusb not found – install it with: smartdisk install")

// libusbErrPipe is LIBUSB_ERROR_PIPE: the endpoint stalled.
const libusbErrPipe = -9

// USBError is a failed libusb call.
type USBError struct {
	Op   string
	Code int
	Name string // libusb_error_name
}

func (e *USBError) Error() string {
	name := e.Name
	if name == "" {
		name = fmt.Sprintf("error %d", e.Code)
	}
	return e.Op + ": " + name
}

// Unwrap maps a stall to sat.ErrStall, which the BOT layer recovers from.
func (e *USBError) Unwrap() error {
	if e.Code == libusbErrPipe {
		return sat.ErrStall
	}
	return nil
}
