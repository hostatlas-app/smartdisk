// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package linux

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/ata"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/nvme"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/sat/sattest"
)

// tree builds a fake /sys (and /dev/disk/by-label) the way the kernel lays it
// out: /sys/block/<name> are symlinks into /sys/devices.
type tree struct {
	t    *testing.T
	root string
}

func newTree(t *testing.T) *tree {
	tr := &tree{t: t, root: t.TempDir()}
	for _, d := range []string{"sys/block", "sys/class/block", "sys/dev/block", "dev/disk/by-label"} {
		tr.mkdir(d)
	}
	return tr
}

func (tr *tree) mkdir(p string) string {
	full := filepath.Join(tr.root, p)
	if err := os.MkdirAll(full, 0o755); err != nil {
		tr.t.Fatal(err)
	}
	return full
}

func (tr *tree) write(p, v string) {
	tr.mkdir(filepath.Dir(p))
	if err := os.WriteFile(filepath.Join(tr.root, p), []byte(v+"\n"), 0o644); err != nil {
		tr.t.Fatal(err)
	}
}

func (tr *tree) link(target, p string) {
	tr.mkdir(filepath.Dir(p))
	if err := os.Symlink(target, filepath.Join(tr.root, p)); err != nil {
		tr.t.Fatal(err)
	}
}

// blockDev adds a block device below devPath (relative to sys/devices) with
// its files; partitions are directories inside it.
func (tr *tree) blockDev(name, devPath string, files map[string]string) string {
	dir := filepath.Join("sys/devices", devPath, "block", name)
	tr.mkdir(dir)
	for k, v := range files {
		tr.write(filepath.Join(dir, k), v)
	}
	tr.link("../devices/"+devPath+"/block/"+name, "sys/block/"+name)
	tr.link("../../devices/"+devPath+"/block/"+name, "sys/class/block/"+name)
	if dev, ok := files["dev"]; ok {
		tr.link("../../devices/"+devPath+"/block/"+name, "sys/dev/block/"+dev)
	}
	return dir
}

func (tr *tree) partition(disk, devPath, name, dev string, size int64) {
	dir := filepath.Join("sys/devices", devPath, "block", disk, name)
	tr.write(filepath.Join(dir, "partition"), "1")
	tr.write(filepath.Join(dir, "dev"), dev)
	tr.write(filepath.Join(dir, "size"), fmt.Sprint(size/512))
	tr.link("../../devices/"+devPath+"/block/"+disk+"/"+name, "sys/class/block/"+name)
	tr.link("../../devices/"+devPath+"/block/"+disk+"/"+name, "sys/dev/block/"+dev)
}

// virtualDev is a device-mapper or RAID device on top of partitions.
func (tr *tree) virtualDev(name, dev string, slaves ...string) {
	dir := filepath.Join("sys/devices/virtual/block", name)
	tr.write(filepath.Join(dir, "dev"), dev)
	tr.mkdir(filepath.Join(dir, "slaves"))
	for _, s := range slaves {
		tr.link("../../../../class/block/"+s, filepath.Join(dir, "slaves", s))
		tr.link("../../../../../virtual/block/"+name, filepath.Join(tr.classDir(s), "holders", name))
	}
	tr.link("../../devices/virtual/block/"+name, "sys/class/block/"+name)
	tr.link("../../devices/virtual/block/"+name, "sys/dev/block/"+dev)
}

// classDir is the real directory of a class/block entry, relative to root.
func (tr *tree) classDir(name string) string {
	real, err := filepath.EvalSymlinks(filepath.Join(tr.root, "sys/class/block", name))
	if err != nil {
		tr.t.Fatal(err)
	}
	rel, _ := filepath.Rel(tr.root, real)
	return rel
}

const (
	sataPath = "pci0000:00/0000:00:17.0/ata1/host0/target0:0:0/0:0:0:0"
	usbDev   = "pci0000:00/0000:00:14.0/usb2/2-1"
	usbPath  = usbDev + "/2-1:1.0/host6/target6:0:0/6:0:0:0"
	nvmePCI  = "pci0000:00/0000:00:1d.0/0000:3d:00.0/nvme/nvme0"
)

// machine is a PC with a SATA disk (two partitions, the second under LVM
// holding /), an NVMe SSD, a USB disk, an SD card, an empty card reader
// and the usual virtual devices.
func machine(t *testing.T) *tree {
	tr := newTree(t)
	sda := tr.blockDev("sda", sataPath, map[string]string{"size": "1953525168", "dev": "8:0", "removable": "0",
		"queue/rotational": "1", "queue/logical_block_size": "512", "device/vendor": "ATA", "device/model": "WDC WD10EZEX-08W"})
	_ = sda
	tr.partition("sda", sataPath, "sda1", "8:1", 512<<20)
	tr.partition("sda", sataPath, "sda2", "8:2", 900<<30)
	tr.virtualDev("dm-0", "253:0", "sda2")

	tr.blockDev("nvme0n1", nvmePCI, map[string]string{"size": "1000215216", "dev": "259:0", "removable": "0",
		"queue/rotational": "0", "queue/logical_block_size": "4096", "device/model": "Samsung SSD 980 PRO 1TB"})
	tr.mkdir("sys/devices/" + nvmePCI + "/nvme0c0n1")
	tr.link("../devices/"+nvmePCI+"/nvme0c0n1", "sys/block/nvme0c0n1")

	tr.blockDev("sdb", usbPath, map[string]string{"size": "7814037168", "dev": "8:16", "removable": "0",
		"queue/rotational": "1", "device/vendor": "WD", "device/model": "Elements 25A3"})
	for k, v := range map[string]string{"idVendor": "1058", "idProduct": "25a3", "manufacturer": "Western Digital",
		"product": "Elements 25A3", "serial": "5758453144", "speed": "5000"} {
		tr.write(filepath.Join("sys/devices", usbDev, k), v)
	}
	tr.partition("sdb", usbPath, "sdb1", "8:17", 4<<40)

	mmc := "platform/fe320000.mmc/mmc_host/mmc1/mmc1:0001"
	tr.blockDev("mmcblk0", mmc, map[string]string{"size": "62333952", "dev": "179:0", "removable": "0",
		"queue/rotational": "0", "device/type": "SD", "device/name": "SD64G"})
	tr.blockDev("sdc", "pci0000:00/0000:00:14.0/usb1/1-3/1-3:1.0/host7/target7:0:0/7:0:0:0",
		map[string]string{"size": "0", "removable": "1", "device/model": "Card Reader"})
	tr.blockDev("vda", "pci0000:00/0000:00:04.0/virtio1", map[string]string{"size": "2048", "queue/rotational": "1", "device/vendor": "0x1af4"})
	tr.mkdir("sys/devices/virtual/block/loop0")
	tr.link("../devices/virtual/block/loop0", "sys/block/loop0")
	tr.mkdir("sys/devices/virtual/block/sr0") // no device link: skipped
	tr.mkdir("sys/devices/virtual/block/sdz")
	tr.link("../devices/virtual/block/sdz", "sys/block/sdz")

	tr.link("../../sdb1", "dev/disk/by-label/My\\x20Backup")
	tr.link("../../sda1", "dev/disk/by-label/EFI")
	return tr
}

const mountinfo = `21 1 253:0 / / rw,relatime shared:1 - ext4 /dev/mapper/vg-root rw
22 21 8:1 / /boot/efi rw,relatime shared:2 - vfat /dev/sda1 rw,fmask=0077
23 21 0:22 / /proc rw,nosuid - proc proc rw
30 21 8:17 / /media/me/My\040Backup rw,nosuid,nodev shared:5 - exfat /dev/sdb1 rw
31 30 8:17 /sub /media/me/My\040Backup/inner rw shared:6 - exfat /dev/sdb1 rw
40 21 0:45 / /srv rw - btrfs /dev/vda rw
broken line
`

func TestList(t *testing.T) {
	tr := machine(t)
	s := Sysfs{Root: filepath.Join(tr.root, "sys")}
	disks, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, d := range disks {
		ids = append(ids, d.ID)
	}
	if want := []string{"mmcblk0", "nvme0n1", "sda", "sdb", "vda"}; !slices.Equal(ids, want) {
		t.Fatalf("ids %v", ids)
	}
	byID := map[string]*disk.Disk{}
	for _, d := range disks {
		byID[d.ID] = d
	}
	sda := byID["sda"]
	if sda.Model != "WDC WD10EZEX-08W" || sda.Protocol != "SATA" || !sda.Internal || sda.Kind() != "HDD" || sda.Size != 1953525168*512 || sda.BlockSize != 512 || sda.USB != nil {
		t.Errorf("sda %+v", sda)
	}
	nv := byID["nvme0n1"]
	if nv.Model != "Samsung SSD 980 PRO 1TB" || nv.Protocol != "PCI-Express" || nv.Kind() != "SSD" || nv.BlockSize != 4096 {
		t.Errorf("nvme %+v", nv)
	}
	usb := byID["sdb"]
	if usb.Protocol != "USB" || usb.Internal || usb.SolidState != nil || usb.Model != "WD Elements 25A3" || usb.USB == nil {
		t.Fatalf("usb %+v", usb)
	}
	if u := usb.USB; u.VendorID != 0x1058 || u.ProductID != 0x25a3 || u.Vendor != "Western Digital" || u.Serial != "5758453144" || u.Speed != 3 {
		t.Errorf("usb %+v", u)
	}
	sd := byID["mmcblk0"]
	if sd.Protocol != "Secure Digital" || sd.Internal || sd.SolidState != nil || sd.Model != "SD64G" {
		t.Errorf("sd %+v", sd)
	}
	if v := byID["vda"]; v.Protocol != "Virtual" || v.Model != "Virtual disk" || v.SolidState != nil {
		t.Errorf("vda %+v", v)
	}

	if _, err := s.Disk("sda1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("partition: %v", err)
	}
	if _, err := s.Disk("sdz"); !errors.Is(err, ErrNotFound) {
		t.Errorf("no device: %v", err)
	}
	if _, err := (Sysfs{Root: filepath.Join(tr.root, "missing")}).List(); err == nil {
		t.Error("missing /sys accepted")
	}
}

func TestModelAndProtocol(t *testing.T) {
	tr := newTree(t)
	tr.blockDev("sda", "pci0000:00/host0/target0:0:0/0:0:0:0", map[string]string{"size": "8", "device/vendor": "Kingston", "device/model": "Kingston DataTraveler"})
	tr.blockDev("sdb", "pci0000:00/host1/target1:0:0/1:0:0:0", map[string]string{"size": "8", "device/model": "SomeDisk"})
	s := Sysfs{Root: filepath.Join(tr.root, "sys")}
	a, _ := s.Disk("sda")
	b, _ := s.Disk("sdb")
	if a.Model != "Kingston DataTraveler" || a.Protocol != "SCSI" || b.Model != "SomeDisk" || a.SolidState != nil {
		t.Errorf("%+v %+v", a, b)
	}
	for in, want := range map[string]int{"1.5": 0, "12": 1, "480": 2, "5000": 3, "10000": 4, "20000": 5, "": -1, "40000": -1} {
		if got := SpeedCode(in); got != want {
			t.Errorf("SpeedCode(%q) = %d", in, got)
		}
	}
}

func TestVolumesAndMounts(t *testing.T) {
	tr := machine(t)
	s := Sysfs{Root: filepath.Join(tr.root, "sys")}
	mounts := ParseMountinfo(strings.NewReader(mountinfo))
	if len(mounts) != 6 || mounts[3].Point != "/media/me/My Backup" || mounts[3].FSType != "exfat" || mounts[3].Source != "/dev/sdb1" || mounts[3].Options != "rw,nosuid,nodev" {
		t.Fatalf("%+v", mounts)
	}
	byLabel := filepath.Join(tr.root, "dev/disk/by-label")

	vols := s.Volumes("sda", mounts, byLabel)
	if len(vols) != 2 {
		t.Fatalf("%+v", vols)
	}
	if v := vols[0]; v.ID != "sda1" || v.Name != "EFI" || v.MountPoint != "/boot/efi" || !v.System() || v.Bytes != 512<<20 {
		t.Errorf("sda1 %+v", v)
	}
	// sda2 carries the LVM volume with /.
	if v := vols[1]; v.ID != "sda2" || v.Name != "/" || v.MountPoint != "/" || !v.System() {
		t.Errorf("sda2 %+v", v)
	}
	if boot, _ := disk.Important(vols); !boot {
		t.Error("the system disk is not important")
	}
	usb := s.Volumes("sdb", mounts, byLabel)
	if len(usb) != 1 || usb[0].Name != "My Backup" || usb[0].MountPoint != "/media/me/My Backup" || usb[0].System() {
		t.Errorf("sdb %+v", usb)
	}
	// btrfs: anonymous device numbers, the source names the partition.
	btrfs := ParseMountinfo(strings.NewReader("50 1 0:31 /@ / rw - btrfs /dev/nvme0n1 rw\n51 50 0:31 /@home /home rw - btrfs /dev/nvme0n1 rw\n60 1 0:99 / /x rw - tmpfs tmpfs rw\n"))
	if v := s.Volumes("nvme0n1", btrfs, byLabel); len(v) != 1 || v[0].MountPoint != "/" || !v[0].System() {
		t.Errorf("btrfs %+v", v)
	}
	if got := s.mountedOn("nvme0n1", btrfs); len(got) != 2 || got[0].Point != "/home" {
		t.Errorf("btrfs mounts %+v", got)
	}
	// A source that is a symlink (/dev/mapper/…) is followed.
	tr.link(filepath.Join(tr.root, "sys/class/block/sdb1"), "dev/mapper/backup")
	link := []Mount{{Dev: "0:40", Point: "/b", Source: filepath.Join(tr.root, "dev/mapper/backup")}}
	if link[0].Source[:5] != "/dev/" {
		link[0].Source = "/dev/../" + link[0].Source // keep the /dev/ prefix the check wants
	}
	if v := s.Volumes("sdb", link, byLabel); v[0].MountPoint != "/b" {
		t.Errorf("symlinked source %+v", v)
	}
	// A disk without partitions is its own volume; unlabeled ones are named
	// after their mount point.
	whole := s.Volumes("nvme0n1", []Mount{{Dev: "259:0", Point: "/data"}}, byLabel)
	if len(whole) != 1 || whole[0].ID != "nvme0n1" || whole[0].Name != "data" {
		t.Errorf("whole %+v", whole)
	}

	on := s.mountedOn("sdb", mounts)
	if len(on) != 2 || on[0].Point != "/media/me/My Backup/inner" {
		t.Errorf("mounted on %+v", on)
	}
	if got := readMounts(filepath.Join(tr.root, "none")); got != nil {
		t.Error("missing mount table")
	}
	p := filepath.Join(tr.root, "mountinfo")
	_ = os.WriteFile(p, []byte(mountinfo), 0o644)
	if got := readMounts(p); len(got) != 6 {
		t.Errorf("%d mounts", len(got))
	}
}

func TestUnescape(t *testing.T) {
	for in, want := range map[string]string{`a\040b`: "a b", `tab\011`: "tab\t", `x\0`: `x\0`, `\999`: `\999`, "plain": "plain"} {
		if got := unescape(in); got != want {
			t.Errorf("unescape(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]string{`My\x20Disk`: "My Disk", `a\xZZ`: `a\xZZ`, `\x2`: `\x2`} {
		if got := udevUnescape(in); got != want {
			t.Errorf("udevUnescape(%q) = %q", in, got)
		}
	}
}

func TestHostDisks(t *testing.T) {
	tr := machine(t)
	s := Sysfs{Root: filepath.Join(tr.root, "sys")}
	for dev, want := range map[string][]string{
		"253:0": {"sda"}, // / on LVM on sda2
		"8:17":  {"sdb"},
		"259:0": {"nvme0n1"},
	} {
		if got := s.HostDisks(s.DevName(dev)); !slices.Equal(got, want) {
			t.Errorf("%s: %v", dev, got)
		}
	}
	if s.DevName("9:9") != "" || s.HostDisks("nothing") != nil {
		t.Error("unknown device")
	}
	// RAID 1 over two disks.
	tr.virtualDev("md0", "9:0", "sda1", "sdb1")
	if got := s.HostDisks("md0"); !slices.Equal(got, []string{"sda", "sdb"}) {
		t.Errorf("raid %v", got)
	}
	if MajorMinor(8<<8|17) != "8:17" || MajorMinor(259<<8) != "259:0" {
		t.Error("major:minor")
	}
	// Large numbers: major bits 12+ sit at bit 44, minor bits 8+ at bit 20.
	if got := MajorMinor(uint64(1)<<44 | 7 | uint64(1)<<20); got != "4096:263" {
		t.Errorf("large numbers %s", got)
	}
}

func TestMountOf(t *testing.T) {
	mounts := ParseMountinfo(strings.NewReader(mountinfo))
	for path, want := range map[string]string{"/srv/www": "/srv", "/srv": "/srv", "/srvx": "/", "/media/me/My Backup/inner/x": "/media/me/My Backup/inner"} {
		if m, ok := mountOf(path, mounts); !ok || m.Point != want {
			t.Errorf("%s: %+v", path, m)
		}
	}
	if _, ok := mountOf("/x", nil); ok {
		t.Error("no mounts")
	}
}

// fakeRun records commands.
type fakeRun struct {
	cmds  []string
	stdin []string
	fail  string // command prefix that fails
}

func (f *fakeRun) run(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
	c := strings.Join(append([]string{name}, args...), " ")
	f.cmds = append(f.cmds, c)
	f.stdin = append(f.stdin, stdin)
	if f.fail != "" && strings.HasPrefix(c, f.fail) {
		return nil, errors.New(name + ": failed")
	}
	return nil, nil
}

func volumesFor(t *testing.T, mounts string) (*Volumes, *fakeRun) {
	tr := machine(t)
	p := filepath.Join(tr.root, "mountinfo")
	if err := os.WriteFile(p, []byte(mounts), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &fakeRun{}
	return &Volumes{Sys: Sysfs{Root: filepath.Join(tr.root, "sys")}, Mountinfo: p, Run: f.run,
		LookPath: func(s string) (string, error) { return "/usr/sbin/" + s, nil }}, f
}

func TestUnmountMount(t *testing.T) {
	v, f := volumesFor(t, mountinfo)
	if err := v.Unmount("sdb"); err != nil {
		t.Fatal(err)
	}
	if err := v.Mount("sdb"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"umount /media/me/My Backup/inner", "umount /media/me/My Backup",
		"mount -t exfat -o rw,nosuid,nodev /dev/sdb1 /media/me/My Backup", "mount -t exfat -o rw /dev/sdb1 /media/me/My Backup/inner",
	}
	if !slices.Equal(f.cmds, want) {
		t.Errorf("%q", f.cmds)
	}
	// Nothing left to mount the second time.
	if err := v.Mount("sdb"); err != nil || len(f.cmds) != 4 {
		t.Error("mounted twice")
	}
	if err := v.Unmount("sda"); err == nil || !strings.Contains(err.Error(), "running system") {
		t.Errorf("system disk: %v", err)
	}
	f.fail = "umount"
	if err := v.Unmount("sdb"); err == nil || !strings.Contains(err.Error(), "unmounting /media/me/My Backup/inner") {
		t.Errorf("umount failure: %v", err)
	}
	f.fail = "mount"
	v.unmounted["sdb"] = []Mount{{Point: "/a"}}
	if err := v.Mount("sdb"); err == nil {
		t.Error("mount failure hidden")
	}
}

func TestFormat(t *testing.T) {
	v, f := volumesFor(t, mountinfo)
	if err := v.Format("sdb", disk.FormatSpec{FS: disk.ExFAT, Name: "Stick"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"umount /media/me/My Backup/inner", "umount /media/me/My Backup", "wipefs --all /dev/sdb",
		"sfdisk --wipe always --wipe-partitions always /dev/sdb", "udevadm settle", "mkfs.exfat -L Stick /dev/sdb1"}
	if !slices.Equal(f.cmds, want) || f.stdin[3] != "label: dos\nstart=2048, type=7\n" {
		t.Errorf("%q %q", f.cmds, f.stdin)
	}
	if len(v.unmounted["sdb"]) != 0 {
		t.Error("formatted file systems would be mounted back")
	}

	v, f = volumesFor(t, "")
	if err := v.Format("nvme0n1", disk.FormatSpec{FS: disk.FAT32, Name: "card", Size: 1 << 30}); err != nil {
		t.Fatal(err)
	}
	if f.cmds[len(f.cmds)-1] != "mkfs.vfat -F 32 -n CARD /dev/nvme0n1p1" || f.stdin[1] != "label: dos\nstart=2048, size=1047552KiB, type=c\n" {
		t.Errorf("%q %q", f.cmds, f.stdin)
	}

	for _, c := range []struct {
		id   string
		spec disk.FormatSpec
		want string
	}{
		{"sdb1", disk.FormatSpec{FS: disk.ExFAT, Name: "x"}, "not a whole disk"},
		{"../sda", disk.FormatSpec{FS: disk.ExFAT, Name: "x"}, "not a whole disk"},
		{"sdb", disk.FormatSpec{FS: disk.APFS, Name: "x"}, "cannot be created on Linux"},
		{"sdb", disk.FormatSpec{FS: disk.FAT32, Name: "much too long name"}, "at most"},
		{"sda", disk.FormatSpec{FS: disk.ExFAT, Name: "x"}, "running system"},
	} {
		v, _ := volumesFor(t, mountinfo)
		if err := v.Format(c.id, c.spec); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %+v: %v", c.id, c.spec, err)
		}
	}

	// Missing tools are reported before anything is erased.
	v, f = volumesFor(t, mountinfo)
	v.LookPath = func(s string) (string, error) {
		if s == "mkfs.exfat" {
			return "", errors.New("not found")
		}
		return s, nil
	}
	if err := v.Format("sdb", disk.FormatSpec{FS: disk.ExFAT, Name: "x"}); err == nil || !strings.Contains(err.Error(), "exfatprogs") || len(f.cmds) != 0 {
		t.Errorf("%v %q", err, f.cmds)
	}
	v.LookPath = func(string) (string, error) { return "", errors.New("not found") }
	if err := v.Format("sdb", disk.FormatSpec{FS: disk.ExFAT, Name: "x"}); err == nil || !strings.Contains(err.Error(), "util-linux") {
		t.Errorf("%v", err)
	}
	for _, step := range []string{"wipefs", "sfdisk", "mkfs.exfat"} {
		v, f := volumesFor(t, "")
		f.fail = step
		if err := v.Format("sdb", disk.FormatSpec{FS: disk.ExFAT, Name: "x"}); err == nil {
			t.Errorf("%s failure hidden", step)
		}
	}
	if PartitionName("mmcblk0", 1) != "mmcblk0p1" || PartitionName("sdab", 2) != "sdab2" {
		t.Error("partition names")
	}
}

func TestExec(t *testing.T) {
	ctx := context.Background()
	if out, err := Exec(ctx, "hello", "cat"); err != nil || string(out) != "hello" {
		t.Errorf("%q %v", out, err)
	}
	if _, err := Exec(ctx, "", "sh", "-c", "echo first; echo 'bad thing' >&2; exit 3"); err == nil || err.Error() != "sh: bad thing" {
		t.Errorf("%v", err)
	}
	if _, err := Exec(ctx, "", "sh", "-c", "exit 4"); err == nil || !strings.Contains(err.Error(), "exit status 4") {
		t.Errorf("%v", err)
	}
}

func TestSGResult(t *testing.T) {
	fixed := func(key, asc, ascq byte) []byte {
		b := make([]byte, 18)
		b[0], b[2], b[12], b[13] = 0x70, key, asc, ascq
		return b
	}
	cases := []struct {
		r    SGResult
		want string
	}{
		{SGResult{}, ""},
		{SGResult{Status: 2, DriverStatus: 0x08, Sense: fixed(5, 0x24, 0)}, "Sense 5/24/00"},
		{SGResult{Status: 2, Sense: []byte{0x72, 0, 0, 0x1D}}, ""},
		{SGResult{Status: 2, Sense: fixed(1, 0, 0x1D)}, ""},
		// 00/1D with the drive's ERR bit set: the command failed
		{SGResult{Status: 2, Sense: []byte{0x70, 0, 0x00, 0x04, 0x51, 0, 0, 10, 0, 0, 0, 0, 0x00, 0x1D}}, "error 04: command aborted (ABRT)"},
		{SGResult{Status: 2}, "rejected"},
		{SGResult{Status: 0x18}, "SCSI status 0x18"},
		{SGResult{HostStatus: 1}, "no connection"},
		{SGResult{HostStatus: 3}, "timed out"},
		{SGResult{HostStatus: 7}, "error 0x07"},
		{SGResult{DriverStatus: 0x06}, "driver reported"},
		{SGResult{Resid: 512}, "512 bytes missing"},
	}
	for _, c := range cases {
		err := c.r.Err()
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: %v", c.r, err)
		}
	}
	if err := (SGResult{Status: 2, Sense: fixed(5, 0x20, 0)}).Err(); !errors.Is(err, sat.ErrCommandFailed) {
		t.Error("check condition must wrap ErrCommandFailed")
	}
	if err := (SGResult{Resid: 1}).Err(); !errors.Is(err, sat.ErrShortData) {
		t.Error("short data")
	}
}

func TestNVMeCommands(t *testing.T) {
	if c := IdentifyController(); c.Opcode != 0x06 || c.CDW10 != 1 || c.NSID != 0 {
		t.Errorf("%+v", c)
	}
	if c := HealthLog(); c.Opcode != 0x02 || c.NSID != 0xFFFFFFFF || c.CDW10 != 127<<16|2 {
		t.Errorf("%+v", c)
	}
	if NVMeStatus(0) != nil || !strings.Contains(NVMeStatus(0x4002).Error(), "0x002") {
		t.Error("status")
	}
}

func TestReadNVMe(t *testing.T) {
	identify, health := sattest.NVMeBuffers()
	admin := func(fail byte) NVMeAdmin {
		return func(cmd NVMeCmd, data []byte) error {
			if cmd.Opcode == fail {
				return errors.New("rejected")
			}
			if cmd.Opcode == 0x06 {
				copy(data, identify)
			} else {
				copy(data, health)
			}
			return nil
		}
	}
	d, err := ReadNVMe(admin(0))
	if err != nil || d.Source != SourceNVMe || !d.HasSMART() {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := ReadNVMe(admin(0x06)); err == nil || !strings.Contains(err.Error(), "IDENTIFY") {
		t.Error(err)
	}
	if _, err := ReadNVMe(admin(0x02)); err == nil || !strings.Contains(err.Error(), "health log") {
		t.Error(err)
	}
	if len(identify) != nvme.IdentifySize {
		t.Fatal("fixture size")
	}
}

func TestReadSAT(t *testing.T) {
	db := drivedb.New("")
	// A SATA drive through SG_IO, simulated by the Bulk-Only test adapter.
	a := sattest.New(t)
	d, err := ReadSAT(a.Device(), nil, db)
	if err != nil || d.Source != SourceSGIO || !d.HasSMART() {
		t.Fatalf("%+v %v", d, err)
	}
	// IDENTIFY rejected: nothing to show.
	a = sattest.New(t)
	a.Reject = func(cdb []byte) bool { return true }
	if d, err := ReadSAT(a.Device(), nil, db); d != nil || err == nil {
		t.Errorf("%+v %v", d, err)
	}
	// Identified, but SMART data unusable.
	a = sattest.New(t)
	a.Sectors[ata.RawSmartData] = append([]byte{1}, make([]byte, 511)...) // checksum broken
	if _, err := ReadSAT(a.Device(), nil, db); err == nil {
		t.Error("corrupt SMART data accepted")
	}
	// Identify data that does not decode.
	a = sattest.New(t)
	a.Sectors[ata.RawIdentify] = make([]byte, 512)
	if _, err := ReadSAT(a.Device(), nil, db); err == nil {
		t.Error("empty identify accepted")
	}

	// Realtek USB-to-NVMe adapter: Realtek's pass-through.
	identify, health := sattest.NVMeBuffers()
	rt := &disk.USB{VendorID: 0x0bda, ProductID: 0x9210}
	d, err = ReadSAT(sattest.NewNVMe(identify, health).Device(), rt, db)
	if err != nil || d.Source != SourceSGIO || !d.HasSMART() {
		t.Fatalf("realtek %+v %v", d, err)
	}
	bad := sattest.NewNVMe(identify, health)
	bad.Reject = func([]byte) bool { return true }
	if _, err := ReadSAT(bad.Device(), rt, db); err == nil {
		t.Error("rejected realtek")
	}
	if _, err := ReadSAT(sattest.NewNVMe(make([]byte, len(identify)), health).Device(), rt, db); err == nil {
		t.Error("adapter without pass-through accepted")
	}
	// Other USB-to-NVMe adapters are not supported.
	if _, err := ReadSAT(sattest.New(t).Device(), &disk.USB{VendorID: 0x0bda, ProductID: 0x9211}, db); err == nil || !strings.Contains(err.Error(), "USB-to-NVMe") {
		t.Errorf("%v", err)
	}
	// A SAT bridge reads the ATA way.
	if d, err := ReadSAT(sattest.New(t).Device(), &disk.USB{VendorID: 0x1058, ProductID: 0x25a3}, db); err != nil || !d.HasSMART() {
		t.Errorf("sat bridge %v", err)
	}
	if !IsNVMe("nvme0n1") || IsNVMe("sda") || !HasSAT("sda") || !HasSAT("hdb") || HasSAT("mmcblk0") {
		t.Error("kinds")
	}
}

func TestDirectFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	df := NewDirectFile(f, true)
	data := []byte("0123456789")
	unaligned := alignedBuf(len(data) + 1)[1:]
	copy(unaligned, data)
	if aligned(unaligned) || !aligned(alignedBuf(8192)) || !aligned(nil) {
		t.Fatal("alignment")
	}
	if n, err := df.WriteAt(unaligned, 0); n != 10 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := df.WriteAt(alignedBuf(4), 10); n != 4 || err != nil {
		t.Fatal(n, err)
	}
	got := alignedBuf(11)[1:]
	if n, err := df.ReadAt(got, 0); n != 10 || err != nil || string(got) != "0123456789" {
		t.Fatalf("%d %v %q", n, err, got)
	}
	whole := alignedBuf(14)
	if n, _ := df.ReadAt(whole, 0); n != 14 {
		t.Errorf("read %d", n)
	}
	if err := df.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Error("scratch file not removed")
	}
	// A raw device is not removed.
	f, _ = os.Create(p)
	if err := NewDirectFile(f, false).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Error("device removed")
	}
}

func TestOSInfo(t *testing.T) {
	rel := "NAME=\"Debian GNU/Linux\"\nVERSION=\"13 (trixie)\"\nPRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\n# comment\nbroken\n"
	if got := OSName(strings.NewReader(rel)); got != "Debian GNU/Linux 13 (trixie)" {
		t.Errorf("%q", got)
	}
	if got := OSName(strings.NewReader("NAME='Arch Linux'\nVERSION=rolling\n")); got != "Arch Linux rolling" {
		t.Errorf("%q", got)
	}
	cpu := "processor\t: 0\nvendor_id\t: GenuineIntel\nmodel name\t: Intel(R) Core(TM) i7-8700 CPU @ 3.20GHz\n"
	if got := CPUModel(strings.NewReader(cpu)); got != "Intel(R) Core(TM) i7-8700 CPU @ 3.20GHz" {
		t.Errorf("%q", got)
	}
	if CPUModel(strings.NewReader("processor : 0\nBogoMIPS : 48.00\n")) != "" {
		t.Error("arm cpuinfo")
	}
}

func TestComponents(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "drivedb.h")
	_ = os.WriteFile(dbPath, []byte("/*\n * $Id: drivedb.h 5600 2024-01-01 $\n */\n"), 0o644)
	db := drivedb.New("")
	db.Path = dbPath
	look := func(s string) (string, error) {
		if s == "mkfs.vfat" {
			return "", errors.New("no")
		}
		return "/usr/sbin/" + s, nil
	}
	cs := Components(db, "/usr/sbin/smartctl", look, func(string) string { return "smartctl 7.4 2023-08-01 r5530" })
	text := fmt.Sprint(cs)
	for _, want := range []string{"Kernel SMART access", "7.4 2023-08-01", "/usr/sbin/mkfs.exfat", "dosfstools"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in %s", want, text)
		}
	}
	cs = Components(drivedb.New(""), "", look, nil)
	if text := fmt.Sprint(cs); !strings.Contains(text, "built-in table only") || !strings.Contains(text, "package smartmontools") {
		t.Error(text)
	}
}
