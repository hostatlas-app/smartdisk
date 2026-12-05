# Testing smartdisk

## Automated (every push, see `.github/workflows/ci.yml`)

| Check | Command |
|---|---|
| Format, vet, lint | `gofmt -l .` · `go vet ./...` · `golangci-lint run ./...` (config in `.golangci.yml`) |
| Unit and integration tests, race detector | `go test -race ./...` – on macOS and on Linux (job "CLI (Linux)") |
| Coverage gate | `go test -coverpkg=./internal/... -coverprofile=cover.out ./...` then `go run ./tools/covergate -profile cover.out -prefix internal/ -exclude '_(darwin|linux)\.go$' -min 97` |
| Fuzzing (decoders of untrusted bytes) | `go test -run='^$' -fuzz='^FuzzDecode$' -fuzztime=45s ./internal/ata` – also `nvme`, `drivedb` (`FuzzParse`, `FuzzRawValue`), `plist`, `pdf`, `sat` |
| Installer | `go test ./scripts/` (runs `install.sh` against a local release server) · `shellcheck scripts/*.sh` |

How the code is tested without hardware:

- **Recorded data.** Sectors of a real WD Elements 12 TB (`internal/ata/testdata`), smartctl JSON of
  an Apple SSD (`internal/smart/testdata`) and `diskutil`/`ioreg` output of a Mac with three disks
  (`internal/macos/testdata`). Serial numbers, UUIDs and volume names are replaced.
- **Emulated USB adapter.** `internal/sat/sattest` speaks Bulk-Only Transport and ATA PASS-THROUGH in
  front of the recorded drive, with injectable stalls, bad status blocks, short transfers and
  rejected commands.
- **Injected everything.** `internal/cli` runs every command against a fake platform, a fake cloud
  (`httptest`), a signed fake release bucket and a ticking clock. Golden files in
  `internal/cli/testdata` and `internal/report/testdata` pin the output; regenerate them with
  `go test ./internal/cli/ ./internal/report/ -update` and review the diff.
- **Shared vectors.** `internal/driveid/testdata/vectors.json` is the source of truth for drive IDs.
  A copy lives in `hostatlas-app/smartdisk-cloud` at `test/fixtures/drive-id-vectors.json` and is
  checked by the cloud Worker; both files must stay in sync.

- **Fake sysfs.** `internal/linux` builds a temporary `/sys` with the kernel's symlink layout (SATA
  disk with LVM, NVMe, USB disk, SD card, card reader, virtual and loop devices), a mount table and
  `/dev/disk/by-label`; the Linux SMART path runs against the emulated adapter from `sattest`.

Not covered automatically: the thin system-call layers (`internal/macos/*_darwin.go`: IOKit, libusb;
`internal/linux/*_linux.go`: SG_IO, NVMe ioctl, O_DIRECT) and everything that needs root or a real
disk. That is what the checklist below is for.

## Hardware checklist (before every release)

Build first: `go build -o smartdisk .`

### Read-only hardware tests (no root)

```bash
SMARTDISK_HW=1 go test -v -run 'HW|Cgo' ./internal/macos/
```

Expected: the internal disk is read through IOKit (model and hours logged); every USB disk's
Bulk-Only interface is found, USB-to-NVMe bridges are named as unsupported.

### Manual checks

Use a USB-to-SATA hard disk (reference: WD Elements 12 TB, `1058:25a3`) and the internal SSD.
Answer **n** to upload questions unless the cloud is being tested.

| # | Command | Expected |
|---|---|---|
| 1 | `./smartdisk` | Picker lists all disks; choosing one shows its report |
| 2 | `./smartdisk info disk0` | Internal SSD: GOOD, power-on hours, data source "macOS IOKit" |
| 3 | `sudo ./smartdisk usb <usb-disk>` | Eject → detach → identify/SMART/device statistics → hand back (≈ 0.5 s); report with "USB (ATA PASS-THROUGH)", hours cross-check ✓; the disk mounts again |
| 4 | `sudo ./smartdisk selftest -status <usb-disk>` | "no self-test running" plus the self-test log; disk handed back |
| 5 | `sudo ./smartdisk selftest <usb-disk>` | Short test runs to "Completed without error" (≈ 2 min), then the report |
| 6 | `sudo ./smartdisk test <usb-disk> -samples 10` | Section lines appear as each finishes; 0 errors; GOOD |
| 7 | Ctrl-C during 5 and 6 | Self-test: aborted; read test: "Stopped", exit 130, no upload question |
| 8 | `./smartdisk info <usb-nvme-disk>` | "Not readable over USB: USB-to-NVMe adapter (…)" |
| 9 | `./smartdisk pdf disk0 -o /tmp/r.pdf` | PDF opens; colours and ✓ marks render |
| 10 | `./smartdisk --info` | Components (smartctl, drive database, libusb, Homebrew) detected |
| 11 | `./smartdisk lookup HD-CVSBR-38SFH` | History from smartdisk.cloud |
| 12 | `./smartdisk update -check` | Latest release from releases.smartdisk.io |
| 13 | `./smartdisk info <uas-disk>` on an ASMedia ASM1051/1053 adapter (UAS) | SMART through macOS in about a second; the disk stays connected (an unsupported log read used to hang the adapter until it reset) |
| 14 | `sudo ./smartdisk usb <uas-disk>` – the disk **not** on the hub of the disk smartdisk runs from | "Switching the adapter from UAS to Bulk-Only"; report; the disk comes back |
| 15 | `sudo ./smartdisk inspect <usb-sata-disk>` | Surface, then one USB session for SMART and the short self-test (≈ 2 min), the disk comes back; cloud history; advice |
| 16 | `sudo ./smartdisk bench <disk>` on an internal SSD and a USB disk | Four results; the test file appears on the volume while it runs and is gone afterwards; on USB 2.0 the connection note |

### Linux

Build with `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o smartdisk .` (or `arm64`). A
container shows the disks of its VM (`docker run --rm --privileged -v $PWD/smartdisk:/usr/local/bin/smartdisk:ro debian smartdisk list`),
but no SMART; the checks below need a real Linux machine.

| # | Command | Expected |
|---|---|---|
| L1 | `smartdisk list` (no root) | All disks with model, size, type and connection; no loop, RAM or partition devices |
| L2 | `sudo smartdisk info <sata-or-nvme>` | Report with data source "Linux SG_IO" (SATA) or "Linux NVMe ioctl" (NVMe) |
| L3 | `sudo smartdisk info <usb-sata-disk>` | Report over USB, data source "Linux SG_IO"; the disk stays mounted |
| L4 | `sudo smartdisk selftest <usb-sata-disk>`, Ctrl-C | Short test starts; Ctrl-C aborts it |
| L5 | `sudo smartdisk bench <disk>` | Four results; reads are not cache-fast (O_DIRECT); the test file is gone afterwards |
| L6 | `sudo smartdisk format <stick> -fs exfat -name Test -confirm <stick>` | One exFAT partition named Test (needs exfatprogs) |
| L7 | `sudo smartdisk wipe <root-disk>` | Refused: holds the running system |
| L8 | `smartdisk about` | Kernel SMART access, smartctl, drive database, mkfs tools detected |

`go build ./tools/linuxprobe` (Linux only) prints what the platform layer sees – disks, volumes with
their roles, and on which disks `/`, `/tmp`, `/boot` lie – without touching any disk.

Not available on the reference machine (synthetic tests only): Seagate FARM, SATA drives on
Apple's AHCI driver (IOKit device statistics), UAS-only adapters.

### Last run

| Date | Version | Machine | Result |
|---|---|---|---|
| 2026-12-03 | main after the Linux port | Mac mini 2018 (Macmini8,1), Ubuntu 24.04.5, kernel 6.8, NVMe APPLE SSD AP0128M, root on LVM | L1, L2 ✓ (NVMe ioctl: 350 h, 96 % life, 0 media errors); without root a clear "needs root" message; `selftest -status` ✓, `selftest` refused for NVMe as intended; `test -samples 10` 9.9 GB at 2.1–2.4 GB/s, 0 errors; `bench -no-write` 1364 MB/s, 3,772 IOPS (no cache effect); linuxprobe: partitions, LVM root marked System, `/` and `/tmp` → nvme0n1 ✓. Found and fixed: bench skipped its write tests on the Linux system disk; erase warning said "starts a Mac". Not run: L3/L4 (no SATA/USB disk), L5 writes, L6, L7 |
| 2026-11-11 | refactor/foundation (pre v0.5.0) | MacBook Pro, macOS 26 | Hardware tests ✓; checks 3, 4, 6 ✓ on WD Elements 12 TB (4,515 h, 0 errors, 9.9 GB read at 101–206 MB/s) |
