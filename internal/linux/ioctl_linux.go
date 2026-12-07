// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package linux

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

const (
	sgIO              = 0x2285     // SG_IO
	nvmeIoctlAdminCmd = 0xC0484E41 // _IOWR('N', 0x41, struct nvme_passthru_cmd)
	sgDxferNone       = -1
	sgDxferFromDev    = -3
	senseLen          = 32
)

// sgIOHdr is struct sg_io_hdr from <scsi/sg.h>.
type sgIOHdr struct {
	InterfaceID    int32
	DxferDirection int32
	CmdLen         uint8
	MxSbLen        uint8
	IovecCount     uint16
	DxferLen       uint32
	Dxferp         uintptr
	Cmdp           uintptr
	Sbp            uintptr
	Timeout        uint32
	Flags          uint32
	PackID         int32
	UsrPtr         uintptr
	Status         uint8
	MaskedStatus   uint8
	MsgStatus      uint8
	SbLenWr        uint8
	HostStatus     uint16
	DriverStatus   uint16
	Resid          int32
	Duration       uint32
	Info           uint32
}

// nvmePassthruCmd is struct nvme_passthru_cmd from <linux/nvme_ioctl.h>.
type nvmePassthruCmd struct {
	Opcode      uint8
	Flags       uint8
	Rsvd1       uint16
	NSID        uint32
	CDW2, CDW3  uint32
	Metadata    uint64
	Addr        uint64
	MetadataLen uint32
	DataLen     uint32
	CDW10       uint32
	CDW11       uint32
	CDW12       uint32
	CDW13       uint32
	CDW14       uint32
	CDW15       uint32
	TimeoutMs   uint32
	Result      uint32
}

// ioctl returns the call's result: for NVMe commands a positive value is
// the command's status code.
func ioctl(f *os.File, req uintptr, arg unsafe.Pointer) (uintptr, error) {
	conn, err := f.SyscallConn()
	if err != nil {
		return 0, err
	}
	var r uintptr
	var errno syscall.Errno
	if err := conn.Control(func(fd uintptr) {
		r, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	}); err != nil {
		return 0, err
	}
	switch errno {
	case 0:
		return r, nil
	case syscall.EPERM, syscall.EACCES:
		return 0, ErrNeedRoot
	}
	return 0, errno
}

// sgExec runs SCSI commands (data-in or none) through SG_IO.
func sgExec(f *os.File) func(cdb, data []byte, timeout time.Duration) error {
	return func(cdb, data []byte, timeout time.Duration) error {
		sense := make([]byte, senseLen)
		h := sgIOHdr{
			InterfaceID:    'S',
			DxferDirection: sgDxferNone,
			CmdLen:         uint8(len(cdb)), //nolint:gosec // G115: sat.Device checks ≤ 16
			MxSbLen:        senseLen,
			Timeout:        uint32(timeout.Milliseconds()), //nolint:gosec // G115: timeouts are seconds
		}
		var pin runtime.Pinner
		defer pin.Unpin()
		pin.Pin(&cdb[0])
		pin.Pin(&sense[0])
		h.Cmdp = uintptr(unsafe.Pointer(&cdb[0]))
		h.Sbp = uintptr(unsafe.Pointer(&sense[0]))
		if len(data) > 0 {
			pin.Pin(&data[0])
			h.DxferDirection = sgDxferFromDev
			h.DxferLen = uint32(len(data)) //nolint:gosec // G115: sat.MaxTransfer bounds it
			h.Dxferp = uintptr(unsafe.Pointer(&data[0]))
		}
		if _, err := ioctl(f, sgIO, unsafe.Pointer(&h)); err != nil {
			return fmt.Errorf("SG_IO: %w", err)
		}
		return SGResult{Status: h.Status, HostStatus: h.HostStatus, DriverStatus: h.DriverStatus,
			Sense: sense[:min(int(h.SbLenWr), senseLen)], Resid: h.Resid}.Err()
	}
}

// nvmeAdmin runs NVMe admin commands with a data-in buffer.
func nvmeAdmin(f *os.File) NVMeAdmin {
	return func(cmd NVMeCmd, data []byte) error {
		if len(data) == 0 {
			return errors.New("nvme: no data buffer")
		}
		var pin runtime.Pinner
		defer pin.Unpin()
		pin.Pin(&data[0])
		c := nvmePassthruCmd{
			Opcode: cmd.Opcode, NSID: cmd.NSID, CDW10: cmd.CDW10, CDW11: cmd.CDW11,
			Addr:      uint64(uintptr(unsafe.Pointer(&data[0]))),
			DataLen:   uint32(len(data)), //nolint:gosec // G115: 4 KiB at most
			TimeoutMs: 10000,
		}
		status, err := ioctl(f, nvmeIoctlAdminCmd, unsafe.Pointer(&c))
		if err != nil {
			return err
		}
		return NVMeStatus(status)
	}
}
