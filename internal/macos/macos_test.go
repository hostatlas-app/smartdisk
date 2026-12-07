// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/plist"
	"github.com/hostatlas-app/smartdisk/internal/sat"
)

// fakeRun serves recorded command output from testdata (and extra entries).
type fakeRun struct {
	t     *testing.T
	extra map[string]string // command line → plist text
	fail  map[string]error
	calls []string
}

func (f *fakeRun) run(_ context.Context, name string, args ...string) ([]byte, error) {
	cmd := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, cmd)
	if err, ok := f.fail[cmd]; ok {
		return nil, err
	}
	if s, ok := f.extra[cmd]; ok {
		return []byte(s), nil
	}
	file := ""
	switch {
	case cmd == "diskutil list -plist physical":
		file = "list.plist"
	case strings.HasPrefix(cmd, "diskutil info -plist "):
		file = "info-" + args[2] + ".plist"
	case strings.HasPrefix(cmd, "ioreg "):
		file = "ioreg-usb.plist"
	case strings.HasPrefix(cmd, "diskutil unmountDisk ") || strings.HasPrefix(cmd, "diskutil mountDisk "):
		return nil, nil
	}
	b, err := os.ReadFile("testdata/" + file)
	if file == "" || err != nil {
		return nil, fmt.Errorf("%s: Could not find disk", name)
	}
	return b, nil
}

func newDisks(t *testing.T) (*Disks, *fakeRun) {
	f := &fakeRun{t: t, extra: map[string]string{}, fail: map[string]error{}}
	return &Disks{Run: f.run}, f
}

func infoPlist(kv map[string]string) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><plist version="1.0"><dict>`)
	for k, v := range kv {
		fmt.Fprintf(&b, "<key>%s</key><string>%s</string>", k, v)
	}
	b.WriteString("</dict></plist>")
	return b.String()
}

func TestListRecordedSystem(t *testing.T) {
	s, f := newDisks(t)
	disks, err := s.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(disks) != 3 {
		t.Fatalf("%d disks", len(disks))
	}
	ssd, rtl, wd := disks[0], disks[1], disks[2]
	if ssd.ID != "disk0" || ssd.Model != "APPLE SSD AP0512Z" || ssd.Protocol != "Apple Fabric" || !ssd.Internal ||
		ssd.SolidState == nil || !*ssd.SolidState || ssd.Size != 500277792768 || ssd.BlockSize != 4096 ||
		ssd.SMARTStatus != "Verified" || ssd.USB != nil {
		t.Errorf("internal SSD %+v", ssd)
	}
	if rtl.ID != "disk4" || rtl.Protocol != "USB" || rtl.USB == nil || rtl.USB.VendorID != 0x0bda || rtl.USB.ProductID != 0x9210 ||
		rtl.USB.Speed != 4 || rtl.USB.Serial != "TESTSERIAL0006" || rtl.USB.Vendor != "Realtek" {
		t.Errorf("Realtek %+v %+v", rtl, rtl.USB)
	}
	// The Elements sits behind a USB hub: the nearest USB device is the adapter, not the hub.
	if wd.ID != "disk12" || wd.Model != "Elements 25A3" || wd.Internal || wd.SMARTStatus != "Not Supported" ||
		wd.Size != 12000105070592 || wd.USB == nil || wd.USB.VendorID != 0x1058 || wd.USB.ProductID != 0x25a3 ||
		wd.USB.Product != "Elements 25A3" || wd.USB.Vendor != "Western Digital" || wd.USB.Speed != 3 {
		t.Errorf("Elements %+v %+v", wd, wd.USB)
	}
	ioregCalls := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "ioreg") {
			ioregCalls++
		}
	}
	if ioregCalls != 1 {
		t.Errorf("ioreg ran %d times", ioregCalls)
	}
}

func TestGetPartitionResolvesParent(t *testing.T) {
	s, _ := newDisks(t)
	s.Run = (&fakeRun{t: t, extra: map[string]string{
		"diskutil info -plist disk12s1": infoPlist(map[string]string{"DeviceIdentifier": "disk12s1", "ParentWholeDisk": "disk12"}),
	}}).run
	d, err := s.Get(context.Background(), "/dev/rdisk12s1")
	if err != nil || d.ID != "disk12" {
		t.Fatalf("got %+v, %v", d, err)
	}
}

func TestGetRefuses(t *testing.T) {
	cases := []struct {
		name  string
		id    string
		extra map[string]string
		want  string
	}{
		{"virtual container", "disk3", nil, "virtual disk"},
		{"invalid id", "sd", nil, "not a valid disk identifier"},
		{"unknown disk", "disk99", nil, "not found"},
		{"parent loop", "disk7", map[string]string{
			"diskutil info -plist disk7": infoPlist(map[string]string{"DeviceIdentifier": "disk7", "ParentWholeDisk": "disk8"}),
			"diskutil info -plist disk8": infoPlist(map[string]string{"DeviceIdentifier": "disk8", "ParentWholeDisk": "disk7"}),
		}, "loops"},
		{"invalid parent", "disk7", map[string]string{
			"diskutil info -plist disk7": infoPlist(map[string]string{"DeviceIdentifier": "disk7", "ParentWholeDisk": "../etc"}),
		}, "invalid parent"},
		{"no identifier", "disk7", map[string]string{
			"diskutil info -plist disk7": infoPlist(map[string]string{"MediaName": "x"}),
		}, "no valid device identifier"},
		{"not a dict", "disk7", map[string]string{
			"diskutil info -plist disk7": `<plist><array/></plist>`,
		}, "not found"},
		{"garbage", "disk7", map[string]string{"diskutil info -plist disk7": `not xml`}, "not found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, f := newDisks(t)
			for k, v := range c.extra {
				f.extra[k] = v
			}
			if _, err := s.Get(context.Background(), c.id); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestListErrors(t *testing.T) {
	s, f := newDisks(t)
	f.fail["diskutil list -plist physical"] = errors.New("diskutil: broken")
	if _, err := s.List(context.Background()); err == nil {
		t.Error("list error ignored")
	}
	s, f = newDisks(t)
	f.fail["diskutil info -plist disk4"] = errors.New("gone")
	if _, err := s.List(context.Background()); err == nil || !strings.Contains(err.Error(), "disk4") {
		t.Errorf("err = %v", err)
	}
}

func TestUSBTreeUnavailable(t *testing.T) {
	s, f := newDisks(t)
	f.fail["ioreg -a -r -c IOUSBHostDevice -l -w0"] = errors.New("ioreg missing")
	d, err := s.Get(context.Background(), "disk12")
	if err != nil || d.USB != nil {
		t.Errorf("got %+v, %v", d.USB, err)
	}
	s.Get(context.Background(), "disk4")
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, "ioreg") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("failed ioreg retried %d times", n)
	}
	// Valid plist that is not an array.
	s, f = newDisks(t)
	f.extra["ioreg -a -r -c IOUSBHostDevice -l -w0"] = `<plist><dict/></plist>`
	if d, _ := s.Get(context.Background(), "disk12"); d.USB != nil {
		t.Error("USB info from a non-array tree")
	}
}

func TestParseInfoDefaults(t *testing.T) {
	m := plist.Dict{"DeviceIdentifier": "disk9", "Size": int64(1000), "DeviceBlockSize": int64(0), "MediaName": "  X  "}
	in, err := ParseInfo(m)
	if err != nil {
		t.Fatal(err)
	}
	if in.Disk.Size != 1000 || in.Disk.BlockSize != 512 || in.Disk.Model != "X" || in.Disk.SolidState != nil || in.Parent != "" {
		t.Errorf("%+v", in.Disk)
	}
	in, _ = ParseInfo(plist.Dict{"DeviceIdentifier": "disk9", "ParentWholeDisk": "disk9", "Size": int64(-5)})
	if in.Parent != "" || in.Disk.Size != 0 {
		t.Errorf("self parent / negative size: %+v %+v", in, in.Disk)
	}
}

func TestFindUSBEdgeCases(t *testing.T) {
	tree := []any{
		"not a dict",
		plist.Dict{"IOObjectClass": "IOUSBHostDevice", "idVendor": int64(70000), "idProduct": int64(-1),
			"IORegistryEntryChildren": []any{plist.Dict{"BSD Name": "disk9"}}},
	}
	u := FindUSB(tree, "disk9")
	if u == nil || u.VendorID != 0 || u.ProductID != 0 {
		t.Errorf("out-of-range IDs: %+v", u)
	}
	if FindUSB(tree, "disk1") != nil {
		t.Error("found a disk that is not in the tree")
	}
	// A BSD node outside any USB device has no adapter.
	if FindUSB([]any{plist.Dict{"BSD Name": "disk2"}}, "disk2") != nil {
		t.Error("USB info without a USB device")
	}
}

func TestWholeDisks(t *testing.T) {
	got := WholeDisks(plist.Dict{"WholeDisks": []any{"disk0", int64(3), "evil; rm", "disk4"}})
	if strings.Join(got, ",") != "disk0,disk4" {
		t.Errorf("got %v", got)
	}
}

func TestVolumes(t *testing.T) {
	f := &fakeRun{t: t, fail: map[string]error{"diskutil mountDisk disk4": errors.New("busy")}}
	v := Volumes{Run: f.run}
	if err := v.Unmount("disk4"); err != nil {
		t.Error(err)
	}
	if err := v.Mount("disk4"); err == nil {
		t.Error("mount error lost")
	}
	if strings.Join(f.calls, ",") != "diskutil unmountDisk disk4,diskutil mountDisk disk4" {
		t.Errorf("calls %v", f.calls)
	}
	var _ sat.Volumes = v

	f = &fakeRun{t: t, extra: map[string]string{
		"diskutil eraseDisk ExFAT Untitled MBR disk6":                                    "",
		"diskutil partitionDisk disk6 2 MBR ExFAT Untitled 3145728B Free Space UNUSED R": "",
		"diskutil eraseDisk APFS Backup Disk GPT disk6":                                  "",
	}}
	v = Volumes{Run: f.run}
	if err := v.Format("disk6", disk.FormatSpec{FS: disk.ExFAT, Name: "Untitled"}); err != nil {
		t.Error(err)
	}
	if err := v.Format("disk6", disk.FormatSpec{FS: disk.ExFAT, Name: "Untitled", Size: 3 << 20}); err != nil {
		t.Error(err)
	}
	if err := v.Format("disk6", disk.FormatSpec{FS: disk.APFS, Name: "Backup Disk"}); err != nil {
		t.Error(err)
	}
	if strings.Join(f.calls, ",") != "diskutil eraseDisk ExFAT Untitled MBR disk6,"+
		"diskutil partitionDisk disk6 2 MBR ExFAT Untitled 3145728B Free Space UNUSED R,"+
		"diskutil eraseDisk APFS Backup Disk GPT disk6" {
		t.Errorf("calls %v", f.calls)
	}
}

func TestExec(t *testing.T) {
	ctx := context.Background()
	out, err := Exec(ctx, "sh", "-c", "echo hi")
	if err != nil || string(out) != "hi\n" {
		t.Errorf("got %q, %v", out, err)
	}
	out, err = Exec(ctx, "sh", "-c", "echo partial; echo broken >&2; exit 3")
	if err == nil || !strings.Contains(err.Error(), "broken") || string(out) != "partial\n" {
		t.Errorf("got %q, %v", out, err)
	}
	if _, err := Exec(ctx, "sh", "-c", "exit 1"); err == nil || !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("err = %v", err)
	}
	if _, err := Exec(ctx, "/nonexistent/tool"); err == nil {
		t.Error("missing tool")
	}
	if NewDisks().Run == nil {
		t.Error("NewDisks without runner")
	}
}

// ---- smartctl ------------------------------------------------------------------

func TestParseSmartctl(t *testing.T) {
	b, err := os.ReadFile("../smart/testdata/smartctl-nvme.json")
	if err != nil {
		t.Fatal(err)
	}
	d, err := ParseSmartctl(b)
	if err != nil || !d.HasSMART() || d.Source != "smartctl" || len(d.SmartctlJSON) != len(b) {
		t.Fatalf("got %+v, %v", d, err)
	}
	_, err = ParseSmartctl([]byte(`{"smartctl":{"exit_status":2,"messages":[{"string":"warn","severity":"warning"},{"string":"Smartctl open device: /dev/disk9 failed: No such device","severity":"error"}]}}`))
	if err == nil || !strings.Contains(err.Error(), "No such device") {
		t.Errorf("err = %v", err)
	}
	_, err = ParseSmartctl([]byte(`{"smartctl":{"exit_status":1}}`))
	if err == nil || !strings.Contains(err.Error(), "does not respond") {
		t.Errorf("err = %v", err)
	}
	// Exit bits above 1 describe the disk, not a failure to read it.
	if d, err := ParseSmartctl([]byte(`{"smartctl":{"exit_status":8},"smart_status":{"passed":false}}`)); err != nil || !d.HasSMART() {
		t.Errorf("got %v, %v", d, err)
	}
	if _, err := ParseSmartctl(nil); err == nil {
		t.Error("empty output")
	}
	if _, err := ParseSmartctl([]byte("{")); err == nil || !strings.Contains(err.Error(), "parse") {
		t.Errorf("err = %v", err)
	}
}

func TestSmartctlRead(t *testing.T) {
	if _, err := (Smartctl{}).Read(context.Background(), "disk0"); !errors.Is(err, ErrNoSmartctl) {
		t.Errorf("err = %v", err)
	}
	var args []string
	s := Smartctl{Path: "/opt/homebrew/bin/smartctl", Run: func(_ context.Context, name string, a ...string) ([]byte, error) {
		args = append([]string{name}, a...)
		// smartctl exits non-zero for disks with problems but still prints JSON.
		return []byte(`{"smartctl":{"exit_status":4},"smart_status":{"passed":true}}`), errors.New("exit status 4")
	}}
	d, err := s.Read(context.Background(), "disk4")
	if err != nil || !d.HasSMART() {
		t.Errorf("got %v, %v", d, err)
	}
	if strings.Join(args, " ") != "/opt/homebrew/bin/smartctl --json -x disk4" {
		t.Errorf("args %v", args)
	}
	s.Run = func(context.Context, string, ...string) ([]byte, error) { return nil, errors.New("killed") }
	if _, err := s.Read(context.Background(), "disk4"); err == nil || !strings.Contains(err.Error(), "killed") {
		t.Errorf("err = %v", err)
	}
}

func TestFindSmartctl(t *testing.T) {
	none := func(string) (string, error) { return "", errors.New("not found") }
	if p := FindSmartctl(func(string) (string, error) { return "/usr/bin/smartctl", nil }, nil); p != "/usr/bin/smartctl" {
		t.Errorf("PATH: %q", p)
	}
	if p := FindSmartctl(none, func(p string) bool { return p == "/usr/local/bin/smartctl" }); p != "/usr/local/bin/smartctl" {
		t.Errorf("fallback: %q", p)
	}
	if p := FindSmartctl(none, func(string) bool { return false }); p != "" {
		t.Errorf("none: %q", p)
	}
	_ = SmartctlPath() // must not panic whether or not smartctl is installed
}

// ---- native ----------------------------------------------------------------------

func elementsSectors(t *testing.T) (ata.Sectors, []byte) {
	t.Helper()
	b, err := os.ReadFile("../ata/testdata/wd-elements-12tb.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct{ Raw map[string]string }
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	raw := map[string][]byte{}
	for k, v := range f.Raw {
		raw[k], _ = base64.StdEncoding.DecodeString(v)
	}
	// IOKit returns log 0x04 as one buffer of pages 0..7.
	devstat := make([]byte, 8*512)
	for p := 0; p < 8; p++ {
		copy(devstat[p*512:], raw[ata.DevStatKey(p)])
	}
	return ata.Sectors{Identify: raw[ata.RawIdentify], SmartData: raw[ata.RawSmartData], Thresholds: raw[ata.RawThresholds],
		SelfTestLog: raw[ata.RawSelfTestLog], ErrorLog: raw[ata.RawErrorLog]}, devstat
}

func TestDecodeNativeATA(t *testing.T) {
	s, devstat := elementsSectors(t)
	db := drivedb.New("")
	d, err := DecodeNative(NativeResult{ATA: s, DevStats: devstat}, db)
	if err != nil {
		t.Fatal(err)
	}
	if d.Source != SourceIOKit || d.PowerOnTime.Hours != 4505 || d.DevStats == nil || d.SmartStatus == nil || !d.SmartStatus.Passed {
		t.Errorf("decoded %+v", d)
	}
	// The drive's own SMART RETURN STATUS overrides the threshold check.
	d, _ = DecodeNative(NativeResult{ATA: s, StatusValid: true, StatusFailing: true}, db)
	if d.SmartStatus == nil || d.SmartStatus.Passed {
		t.Error("failing status ignored")
	}
	if _, err := DecodeNative(NativeResult{ATA: ata.Sectors{Identify: []byte{1}}}, db); err == nil {
		t.Error("short identify accepted")
	}
}

func TestDecodeNativeNVMe(t *testing.T) {
	id := make([]byte, 4096)
	copy(id[4:], "SERIAL0000000000000 ")
	copy(id[24:], "APPLE SSD AP0512Z")
	health := make([]byte, 512)
	health[1], health[2] = 0x3A, 0x01 // 314 K = 41 °C
	d, err := DecodeNative(NativeResult{NVMe: true, NVMeIdentify: id, NVMeHealth: health}, nil)
	if err != nil || d.Source != SourceIOKit || d.NvmeLog == nil || d.ModelName != "APPLE SSD AP0512Z" {
		t.Fatalf("got %+v, %v", d, err)
	}
	if _, err := DecodeNative(NativeResult{NVMe: true}, nil); err == nil {
		t.Error("empty NVMe data accepted")
	}
}

func TestReaderFallback(t *testing.T) {
	ctx := context.Background()
	s, _ := elementsSectors(t)
	native := func(string) (NativeResult, error) { return NativeResult{ATA: s}, nil }
	noNative := func(string) (NativeResult, error) { return NativeResult{}, ErrNoNativeSMART }
	ctlOK := Smartctl{Path: "smartctl", Run: func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"smart_status":{"passed":true}}`), nil
	}}
	ctlEmpty := Smartctl{Path: "smartctl", Run: func(context.Context, string, ...string) ([]byte, error) {
		return []byte(`{"smartctl":{"exit_status":2}}`), nil
	}}
	db := drivedb.New("")

	if d, err := (Reader{Native: native, Smartctl: ctlOK, DB: db}).Read(ctx, "disk0"); err != nil || d.Source != SourceIOKit {
		t.Errorf("native: %v %v", d, err)
	}
	if d, err := (Reader{Native: noNative, Smartctl: ctlOK, DB: db}).Read(ctx, "disk4"); err != nil || d.Source != "smartctl" {
		t.Errorf("fallback: %v %v", d, err)
	}
	if _, err := (Reader{Native: noNative, Smartctl: ctlEmpty, DB: db}).Read(ctx, "disk4"); !errors.Is(err, ErrNoNativeSMART) {
		t.Errorf("useless fallback must keep the native error: %v", err)
	}
	if _, err := (Reader{Native: noNative, DB: db}).Read(ctx, "disk4"); !errors.Is(err, ErrNoNativeSMART) {
		t.Errorf("no smartctl: %v", err)
	}
	if _, err := (Reader{DB: db}).Read(ctx, "disk4"); !errors.Is(err, ErrNoNativeSMART) {
		t.Errorf("no native reader: %v", err)
	}
}

func TestIOReturnString(t *testing.T) {
	cases := map[string]string{
		IOReturnString(0xe00002c5, 4): "SMART data: device is opened exclusively by another program",
		IOReturnString(0xe00002c1, 1): "driver plug-in: not permitted",
		IOReturnString(0xdeadbeef, 9): "IOKit: 0xdeadbeef",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestUSBError(t *testing.T) {
	stall := &USBError{Op: "libusb_bulk_transfer", Code: -9, Name: "LIBUSB_ERROR_PIPE"}
	if !errors.Is(stall, sat.ErrStall) || stall.Error() != "libusb_bulk_transfer: LIBUSB_ERROR_PIPE" {
		t.Errorf("stall %v", stall)
	}
	other := &USBError{Op: "libusb_open", Code: -3}
	if errors.Is(other, sat.ErrStall) || other.Error() != "libusb_open: error -3" {
		t.Errorf("other %v", other)
	}
}

func TestLibusbCandidates(t *testing.T) {
	got := LibusbCandidates("/Applications/SmartDisk.app/Contents/Helpers/smartdisk")
	if got[0] != "/Applications/SmartDisk.app/Contents/Frameworks/libusb-1.0.0.dylib" {
		t.Errorf("bundled copy not first: %v", got)
	}
	if len(got) != len(LibusbPaths)+1 || got[1] != LibusbPaths[0] {
		t.Errorf("fallbacks %v", got)
	}
	if got := LibusbCandidates(""); len(got) != len(LibusbPaths) {
		t.Errorf("without executable: %v", got)
	}
	if engineExecutable() == "" {
		t.Error("test binary has no executable path")
	}
}

func TestHostDisks(t *testing.T) {
	apfs := plist.Dict{"DeviceIdentifier": "disk3s3s1", "ParentWholeDisk": "disk3",
		"APFSPhysicalStores": []any{plist.Dict{"APFSPhysicalStore": "disk0s2"}, plist.Dict{"APFSPhysicalStore": "disk5s2"},
			plist.Dict{"APFSPhysicalStore": "disk0s2"}, "junk"}}
	if got := HostDisks(apfs); strings.Join(got, ",") != "disk0,disk5" {
		t.Errorf("APFS: %v", got)
	}
	hfs := plist.Dict{"DeviceIdentifier": "disk12s2", "ParentWholeDisk": "disk12"}
	if got := HostDisks(hfs); strings.Join(got, ",") != "disk12" {
		t.Errorf("HFS: %v", got)
	}
	if got := HostDisks(plist.Dict{"ParentWholeDisk": "nonsense"}); len(got) != 0 {
		t.Errorf("invalid: %v", got)
	}

	d := &Disks{Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "info -plist disk12s2" {
			return nil, errors.New("unexpected " + strings.Join(args, " "))
		}
		return []byte(`<plist><dict><key>ParentWholeDisk</key><string>disk12</string></dict></plist>`), nil
	}}
	if got, err := d.HostDisks(context.Background(), "disk12s2"); err != nil || strings.Join(got, ",") != "disk12" {
		t.Errorf("HostDisks: %v %v", got, err)
	}
	if _, err := d.HostDisks(context.Background(), "disk1"); err == nil {
		t.Error("diskutil error not reported")
	}
}

func TestParseVolumes(t *testing.T) {
	list, apfs := load(t, "volumes-list.plist"), load(t, "volumes-apfs.plist")
	vols := ParseVolumes(list, apfs, func(mount string) bool { return mount == "/Volumes/Old Backups" })
	var names []string
	for _, v := range vols {
		names = append(names, v.Name)
	}
	if strings.Join(names, ",") != "Work - Data,Preboot,Work,Projects,Old Backups" {
		t.Fatalf("volumes %q", names)
	}
	if !vols[2].System() || vols[1].Visible() || !vols[3].Visible() || vols[3].Roles != nil || vols[3].Bytes != 197429833728 {
		t.Errorf("roles %+v", vols)
	}
	if !vols[4].Backup || vols[4].MountPoint != "/Volumes/Old Backups" || vols[4].ID != "disk4s3" {
		t.Errorf("hfs %+v", vols[4])
	}
	if boot, backup := disk.Important(vols); !boot || !backup {
		t.Error("important")
	}
	if got := ParseVolumes(list, plist.Dict{}, func(string) bool { return false }); len(got) != 1 || got[0].Backup {
		t.Errorf("without APFS %+v", got)
	}

	f := &fakeRun{t: t, extra: map[string]string{
		"diskutil list -plist disk4": string(mustRead(t, "volumes-list.plist")),
		"diskutil apfs list -plist":  string(mustRead(t, "volumes-apfs.plist")),
	}}
	got, err := (&Disks{Run: f.run}).Volumes(context.Background(), "disk4")
	if err != nil || len(got) != 5 {
		t.Errorf("%v %d", err, len(got))
	}
	f = &fakeRun{t: t, extra: map[string]string{"diskutil list -plist disk4": string(mustRead(t, "volumes-list.plist"))},
		fail: map[string]error{"diskutil apfs list -plist": errors.New("no APFS")}}
	if got, err := (&Disks{Run: f.run}).Volumes(context.Background(), "disk4"); err != nil || len(got) != 1 {
		t.Errorf("without apfs list: %v %d", err, len(got))
	}
	f = &fakeRun{t: t, fail: map[string]error{"diskutil list -plist disk9": errors.New("no such disk")}}
	if _, err := (&Disks{Run: f.run}).Volumes(context.Background(), "disk9"); err == nil {
		t.Error("error lost")
	}
	if isBackupFolder(t.TempDir()) {
		t.Error("an empty folder holds no backups")
	}
	dir := t.TempDir()
	_ = os.Mkdir(filepath.Join(dir, "Backups.backupdb"), 0o700)
	if !isBackupFolder(dir) {
		t.Error("Backups.backupdb not found")
	}
}

func mustRead(t *testing.T, file string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + file)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func load(t *testing.T, file string) plist.Dict {
	t.Helper()
	v, err := plist.Parse(mustRead(t, file))
	if err != nil {
		t.Fatal(err)
	}
	d, _ := v.(plist.Dict)
	return d
}
