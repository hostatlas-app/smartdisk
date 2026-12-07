// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package sat_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/sat/sattest"
)

func TestRealtekCDB(t *testing.T) {
	want := []byte{0xE4, 0x00, 0x10, 0x06, 0x01, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
	if got := sat.RealtekCDB(sat.NVMeIdentify, 1, 4096); !bytes.Equal(got, want) {
		t.Errorf("identify % x", got)
	}
	if got := sat.RealtekCDB(sat.NVMeGetLogPage, 2, 512); !bytes.Equal(got[:5], []byte{0xE4, 0x00, 0x02, 0x02, 0x02}) {
		t.Errorf("log page % x", got)
	}
}

func TestReadNVMe(t *testing.T) {
	id, health := sattest.NVMeBuffers()
	a := sattest.NewNVMe(id, health)
	var steps []string
	gotID, gotHealth, err := a.Device().ReadNVMe(func(f string, _ ...any) { steps = append(steps, f) })
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotID, id) || !bytes.Equal(gotHealth, health) {
		t.Error("buffers differ")
	}
	if len(a.CDBs) != 2 || !bytes.Equal(a.CDBs[0], sat.RealtekCDB(sat.NVMeIdentify, 1, 4096)) ||
		!bytes.Equal(a.CDBs[1], sat.RealtekCDB(sat.NVMeGetLogPage, 2, 512)) {
		t.Errorf("CDBs % x", a.CDBs)
	}
	if len(steps) != 2 {
		t.Errorf("steps %q", steps)
	}
}

func TestReadNVMeFailures(t *testing.T) {
	id, health := sattest.NVMeBuffers()
	nolog := func(string, ...any) {}

	// A SAT bridge rejects the vendor command.
	_, _, err := sattest.New(t).Device().ReadNVMe(nolog)
	if !errors.Is(err, sat.ErrCommandFailed) || !strings.Contains(err.Error(), "Realtek's NVMe pass-through") ||
		!strings.Contains(err.Error(), "Sense 5/24/00") {
		t.Errorf("SAT bridge: %v", err)
	}
	// An adapter that answers with zeros.
	a := sattest.NewNVMe(make([]byte, 4096), health)
	if _, _, err := a.Device().ReadNVMe(nolog); err == nil || !strings.Contains(err.Error(), "no model") {
		t.Errorf("zeros: %v", err)
	}
	// The health log fails: the identity is still returned.
	a = sattest.NewNVMe(id, health)
	a.Reject = func(cdb []byte) bool { return cdb[3] == sat.NVMeGetLogPage }
	gotID, gotHealth, err := a.Device().ReadNVMe(nolog)
	if err == nil || !strings.Contains(err.Error(), "NVMe health log") || gotID == nil || gotHealth != nil {
		t.Errorf("health log: %v", err)
	}
	// The emulated RTL9210 only knows these two commands.
	a = sattest.NewNVMe(id, health)
	if err := a.Device().Command(sat.RealtekCDB(0x14, 1, 0), nil, 0); !errors.Is(err, sat.ErrCommandFailed) {
		t.Errorf("self-test command: %v", err)
	}
	if err := a.Device().Command(sat.PassThroughIn(sat.TaskFile{Command: 0xEC}, 1), make([]byte, 512), 0); !errors.Is(err, sat.ErrCommandFailed) {
		t.Errorf("ATA command: %v", err)
	}
}
