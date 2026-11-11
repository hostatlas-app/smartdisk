// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package macos

import (
	"errors"
	"fmt"

	"github.com/hostatlas-app/smartdisk/internal/sat"
)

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
