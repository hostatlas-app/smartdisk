// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package sat_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/sat/sattest"
)

// fakeHandle records the session's driver handling around a fake adapter.
type fakeHandle struct {
	*sattest.Adapter
	calls                               []string
	detachErr, claimErr, attErr, altErr error
}

func (h *fakeHandle) DetachKernelDriver(i int) error {
	h.calls = append(h.calls, fmt.Sprint("detach ", i))
	return h.detachErr
}
func (h *fakeHandle) AttachKernelDriver(i int) error {
	h.calls = append(h.calls, fmt.Sprint("attach ", i))
	return h.attErr
}
func (h *fakeHandle) ClaimInterface(i int) error {
	h.calls = append(h.calls, fmt.Sprint("claim ", i))
	return h.claimErr
}
func (h *fakeHandle) SetAltSetting(i, alt int) error {
	h.calls = append(h.calls, fmt.Sprintf("alt %d %d", i, alt))
	return h.altErr
}
func (h *fakeHandle) ReleaseInterface(i int) error {
	h.calls = append(h.calls, fmt.Sprint("release ", i))
	return nil
}

type fakeVolumes struct {
	h                  *fakeHandle
	unmountErr, mntErr error
}

func (v *fakeVolumes) Unmount(id string) error {
	v.h.calls = append(v.h.calls, "unmount "+id)
	return v.unmountErr
}
func (v *fakeVolumes) Mount(id string) error {
	v.h.calls = append(v.h.calls, "mount "+id)
	return v.mntErr
}

func newSession(t *testing.T) (*fakeHandle, *fakeVolumes) {
	h := &fakeHandle{Adapter: sattest.New(t)}
	return h, &fakeVolumes{h: h}
}

func TestSessionHappyPath(t *testing.T) {
	h, vol := newSession(t)
	var logs []string
	logf := func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }
	var model string
	err := sat.Session(h, vol, "disk4", logf, func(d *sat.Device) error {
		h.calls = append(h.calls, "fn")
		s, err := d.ReadSectors(drivedb.New(""), logf)
		if err != nil {
			return err
		}
		id, _ := ata.ParseIdentify(s.Identify)
		model = id.Model
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if model != "WDC WD120EDBZ-11B1HA0" {
		t.Errorf("model %q", model)
	}
	want := "unmount disk4,detach 0,claim 0,alt 0 0,fn,release 0,attach 0"
	if got := strings.Join(h.calls, ","); got != want {
		t.Errorf("calls\n got %s\nwant %s", got, want)
	}
	if j := strings.Join(logs, "\n"); !strings.Contains(j, "Handing the disk back") || strings.Contains(j, "UAS") {
		t.Errorf("logs %q", logs)
	}
}

// An adapter macOS drives with UAS is switched to its Bulk-Only setting
// before the first command – sent in the UAS setting, they hang it.
func TestSessionSwitchesUASAdaptersToBulkOnly(t *testing.T) {
	h, vol := newSession(t)
	h.Config = sattest.Concat([]byte{9, 2, 0, 0, 2, 1, 0, 0x80, 50},
		[]byte{9, 4, 0, 0, 2, 8, 6, 0x50, 0}, []byte{7, 5, sattest.EpIn, 2, 0, 2, 0}, []byte{7, 5, sattest.EpOut, 2, 0, 2, 0},
		[]byte{9, 4, 0, 1, 4, 8, 6, 0x62, 0}, []byte{7, 5, 0x83, 2, 0, 2, 0}, []byte{7, 5, 0x04, 2, 0, 2, 0})
	var logs []string
	err := sat.Session(h, vol, "disk7", func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
		func(*sat.Device) error { h.calls = append(h.calls, "fn"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(h.calls, ","); got != "unmount disk7,detach 0,claim 0,alt 0 0,fn,release 0,attach 0" {
		t.Errorf("calls %s", got)
	}
	if !strings.Contains(strings.Join(logs, "\n"), "Switching the adapter from UAS to Bulk-Only") {
		t.Errorf("logs %q", logs)
	}
	// An adapter that refuses the switch gets no command and is handed back.
	h, vol = newSession(t)
	h.altErr = errors.New("LIBUSB_ERROR_IO")
	err = sat.Session(h, vol, "disk7", nolog, func(*sat.Device) error { t.Error("fn called"); return nil })
	if err == nil || !strings.Contains(err.Error(), "cannot switch the adapter to Bulk-Only") {
		t.Errorf("err %v", err)
	}
	if got := strings.Join(h.calls, ","); !strings.HasSuffix(got, "alt 0 0,release 0,attach 0") {
		t.Errorf("calls %s", got)
	}
}

func TestSessionAlwaysHandsBack(t *testing.T) {
	boom := errors.New("boom")
	t.Run("fn fails", func(t *testing.T) {
		h, vol := newSession(t)
		err := sat.Session(h, vol, "disk4", nolog, func(*sat.Device) error { return boom })
		if !errors.Is(err, boom) {
			t.Errorf("err = %v", err)
		}
		if got := strings.Join(h.calls, ","); !strings.HasSuffix(got, "release 0,attach 0") {
			t.Errorf("calls %s", got)
		}
	})
	t.Run("fn panics", func(t *testing.T) {
		h, vol := newSession(t)
		func() {
			defer func() { _ = recover() }()
			_ = sat.Session(h, vol, "disk4", nolog, func(*sat.Device) error { panic("bug") })
		}()
		if got := strings.Join(h.calls, ","); !strings.HasSuffix(got, "release 0,attach 0") {
			t.Errorf("calls %s", got)
		}
	})
	t.Run("claim fails", func(t *testing.T) {
		h, vol := newSession(t)
		h.claimErr = boom
		err := sat.Session(h, vol, "disk4", nolog, func(*sat.Device) error { t.Error("fn called"); return nil })
		if !errors.Is(err, boom) || !strings.Contains(err.Error(), "claim") {
			t.Errorf("err = %v", err)
		}
		if got := strings.Join(h.calls, ","); got != "unmount disk4,detach 0,claim 0,release 0,attach 0" {
			t.Errorf("calls %s", got)
		}
	})
	t.Run("re-attach fails is reported", func(t *testing.T) {
		h, vol := newSession(t)
		h.attErr = boom
		var logs []string
		err := sat.Session(h, vol, "disk4", func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }, func(*sat.Device) error { return nil })
		if err != nil {
			t.Error(err)
		}
		if !strings.Contains(strings.Join(logs, "\n"), "re-plug") {
			t.Errorf("logs %q", logs)
		}
	})
}

func TestSessionEarlyFailures(t *testing.T) {
	boom := errors.New("boom")
	t.Run("descriptor unreadable", func(t *testing.T) {
		h, vol := newSession(t)
		h.CtrlErr = boom
		if err := sat.Session(h, vol, "disk4", nolog, nil); !errors.Is(err, boom) {
			t.Errorf("err = %v", err)
		}
		if len(h.calls) != 0 {
			t.Errorf("calls %v", h.calls)
		}
	})
	t.Run("no BOT interface", func(t *testing.T) {
		h, vol := newSession(t)
		h.Config = []byte{9, 2, 9, 0, 0, 1, 0, 0x80, 50}
		if err := sat.Session(h, vol, "disk4", nolog, nil); !errors.Is(err, sat.ErrNoBOT) {
			t.Errorf("err = %v", err)
		}
		if len(h.calls) != 0 {
			t.Errorf("disk touched: %v", h.calls)
		}
	})
	t.Run("disk busy", func(t *testing.T) {
		h, vol := newSession(t)
		vol.unmountErr = boom
		if err := sat.Session(h, vol, "disk4", nolog, nil); !errors.Is(err, boom) || !strings.Contains(err.Error(), "in use") {
			t.Errorf("err = %v", err)
		}
		if got := strings.Join(h.calls, ","); got != "unmount disk4" {
			t.Errorf("calls %s", got)
		}
	})
	t.Run("detach fails remounts", func(t *testing.T) {
		h, vol := newSession(t)
		h.detachErr = boom
		vol.mntErr = errors.New("mount failed")
		err := sat.Session(h, vol, "disk4", nolog, nil)
		if !errors.Is(err, boom) || !errors.Is(err, vol.mntErr) {
			t.Errorf("err = %v", err)
		}
		if got := strings.Join(h.calls, ","); got != "unmount disk4,detach 0,mount disk4" {
			t.Errorf("calls %s", got)
		}
	})
}
