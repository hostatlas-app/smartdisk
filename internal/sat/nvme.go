// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package sat

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/hostatlas-app/smartdisk/internal/nvme"
)

// USB-to-NVMe adapters do not speak SAT. Realtek's (RTL9210 and relatives,
// smartmontools "-d sntrealtek") wrap NVMe admin commands in the vendor
// SCSI command 0xE4: the transfer length, the opcode and the low byte of
// CDW10. It only carries Identify and Get Log Page, and log pages of at
// most 512 bytes – exactly what a health check needs.
const (
	RealtekPassThrough = 0xE4

	NVMeGetLogPage = 0x02
	NVMeIdentify   = 0x06

	nvmeIdentifyController = 0x01 // CNS
	nvmeLogHealth          = 0x02 // SMART / Health Information
)

// RealtekCDB is the pass-through of an NVMe admin command reading size bytes.
func RealtekCDB(opcode, cdw10 byte, size int) []byte {
	cdb := make([]byte, 16)
	cdb[0] = RealtekPassThrough
	binary.LittleEndian.PutUint16(cdb[1:], uint16(size)) //nolint:gosec // G115: callers read 512 or 4096 bytes
	cdb[3] = opcode
	cdb[4] = cdw10
	return cdb
}

// realtek runs one NVMe admin command through a Realtek adapter.
func (d *Device) realtek(opcode, cdw10 byte, size int) ([]byte, error) {
	buf := make([]byte, size)
	if err := d.Command(RealtekCDB(opcode, cdw10, size), buf, SpinUpTimeout); err != nil {
		return nil, d.withSense(err)
	}
	return buf, nil
}

// ReadNVMe reads Identify Controller and the SMART / Health log of the SSD
// behind a Realtek adapter.
func (d *Device) ReadNVMe(logf func(string, ...any)) (identify, health []byte, err error) {
	logf("Reading identify data …")
	identify, err = d.realtek(NVMeIdentify, nvmeIdentifyController, nvme.IdentifySize)
	if err != nil {
		return nil, nil, fmt.Errorf("NVMe IDENTIFY failed – the adapter probably does not support Realtek's NVMe pass-through: %w", err)
	}
	// An adapter that ignores the command may still send zeros.
	if bytes.Equal(identify[24:64], make([]byte, 40)) {
		return nil, nil, errors.New("NVMe IDENTIFY returned no model – the adapter does not pass NVMe commands through")
	}
	logf("Reading the health log …")
	health, err = d.realtek(NVMeGetLogPage, nvmeLogHealth, nvme.HealthSize)
	if err != nil {
		return identify, nil, fmt.Errorf("NVMe health log: %w", err)
	}
	return identify, health, nil
}
