# smartdisk

A fast disk health check for the macOS and Linux terminal, in the spirit of CrystalDiskInfo:
health verdict (GOOD / CAUTION / BAD), power-on hours, temperature, SMART attributes,
a surface read test, PDF reports, SMART for USB hard disks (which macOS normally does not
allow) – and the HostAtlas SmartDisk Cloud, which stores reports unmodified under a unique ID.

Copyright (c) 2026 HostAtlas Technologies LLC. Licensed under the
[Apache License, Version 2.0](LICENSE).

## Highlights

- **Native SMART on macOS** – reads NVMe and SATA health data directly through IOKit; no kernel
  extension, no extra tools.
- **Linux** – the same commands on Linux (amd64 and arm64, one static binary): disks from sysfs,
  SMART through the kernel's SG_IO and NVMe ioctls – USB disks included, without ejecting them.
- **SMART over USB** – reads USB hard disks that macOS normally hides, by speaking USB Bulk-Only
  and SCSI ATA PASS-THROUGH itself (read-only commands, the disk is handed back afterwards).
- **Tamper detection** – compares SMART with the drive's independent ATA Device Statistics and the
  Seagate FARM log to expose reset SMART values on used drives.
- **Used-drive check** – one command reads the surface, SMART and the drive's self-test, looks up
  its history in the cloud and advises: recommended, caution or avoid.
- **Read test & self-tests** – sampled or full surface scan of the raw device; start and evaluate
  the drive's own short/extended self-test.
- **CrystalDiskInfo-style rating** – GOOD / CAUTION / BAD with reasons, power-on hours, temperature
  history, SMR/CMR, usage profile, known firmware issues, full attribute table.
- **Reports** – colour terminal output, PDF export, and the open **HostAtlas SmartDisk Cloud**: every
  check gets a shareable report ID, every drive a stable drive ID with its full history.

## Install

```bash
curl -fsSL https://releases.smartdisk.io/install.sh | sh
```

The installer downloads the binary for your Mac (Apple Silicon or Intel) or Linux machine
(x86-64 or ARM64) from
<https://releases.smartdisk.io>, checks the release's **Ed25519 signature** on `checksums.txt`
(the same key `smartdisk update` uses) and the binary's SHA-256, and installs it to
`/usr/local/bin` (using `sudo` if needed, so that `sudo smartdisk …` finds it).
The signature check needs OpenSSL 3 (standard on current Linux; on macOS `brew install openssl` –
the built-in LibreSSL cannot check Ed25519, the installer then warns and checks only the SHA-256).
Options: `SMARTDISK_VERSION=v0.4.0` for a specific version, `SMARTDISK_INSTALL_DIR=…` for
another directory, `SMARTDISK_REQUIRE_SIGNATURE=1` to refuse installing without the signature check.

smartdisk runs on **macOS** and **Linux**. On Linux, reading SMART needs root:
`sudo smartdisk`. See [Linux](#linux) for what differs.

Update to the latest release at any time:

```bash
smartdisk update            # or: smartdisk update -check
```

`smartdisk update` only installs a new binary when every check passes:

- **Origin:** all downloads come over HTTPS from the same server as `version.json`
  (releases.smartdisk.io) and from the folder of the announced version; redirects to other
  hosts are refused.
- **Signature:** `checksums.txt` must carry a valid Ed25519 signature for the public key compiled
  into smartdisk – a tampered release bucket cannot push a manipulated binary.
- **Checksum:** the binary's SHA-256 must match `checksums.txt`.
- **Version:** the new binary is run once with `--version` and must report the announced version,
  so an older (genuinely signed) release cannot be passed off as a newer one. In a terminal, smartdisk
checks at most once a day whether a newer version exists and prints a one-line hint
(`SMARTDISK_NO_UPDATE_CHECK=1` turns this off).

The smartdisk inside **SmartDisk for Mac** (`SmartDisk.app/Contents/Helpers`, linked to
`/usr/local/bin/smartdisk` by the app's "Install Command Line Tool…") is updated together with the
app: there `smartdisk update` points to SmartDisk → Check for Updates… and replaces nothing, and
the daily hint stays off. A smartdisk installed with Homebrew is updated with
`brew upgrade smartdisk`; `smartdisk update` says so and leaves Homebrew's copy alone.

**Release key changed after v0.6.2.** Releases from v0.7.0 on are signed with a new key. A smartdisk
v0.4.0–v0.6.2 installed with `install.sh` refuses them (`smartdisk update` reports a signature error
and replaces nothing); run the install command above once to move to the new key. Homebrew and
SmartDisk for Mac are not affected.

## Quick start

```bash
smartdisk                   # choose a disk from the list
```

Or build from source:

```bash
git clone git@github.com:hostatlas-app/smartdisk.git
cd smartdisk
go build -o smartdisk .
./smartdisk
```

```
━━ disk12 · WDC WD120EDBZ-11B1HA0 ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━
  Health                  ● GOOD
  Model                   WDC WD120EDBZ-11B1HA0
  Serial number           5QG65M7F
  Drive ID                HD-CVSBR-38SFH
  Capacity                12.0 TB  (12,000,138,625,024 bytes)
  Type                    HDD, 7,200 rpm, 3.5"
  Interface               USB 3 (5 Gbit/s) · SATA (current 6.0 Gb/s) · external
  Temperature             37 °C
  Power-on hours          4,505 h  (≈ 188 days)
  Power cycles            919
  Usage                   ≈ 4.9 h per power-on – regular desktop or external-drive use
  Hours cross-check       ✓ consistent – SMART 4,505 h · device statistics 4,505 h
  Lifetime temperature    highest 54 °C (lowest 18 °C), rated max 65 °C
  Last self-test          Short offline – Completed without error (at 4,505 h)
  Data source             USB (ATA PASS-THROUGH)
```

## Requirements

- macOS (Apple Silicon or Intel), or Linux (x86-64 or ARM64, kernel with SG_IO – any current distribution)
- To build: Go ≥ 1.26; on macOS also the Xcode Command Line Tools (cgo). The Linux build needs no cgo:
  `CGO_ENABLED=0 GOOS=linux go build .`

`list`, `info`, `test` and `pdf` need **nothing else**: SMART data is read directly through
Apple's IOKit interfaces, and the binary only links against system frameworks.

Optional helpers:

| Package | Used for |
|---|---|
| [libusb](https://libusb.info/) | required for `smartdisk usb` (SMART over USB); loaded at runtime |
| [smartmontools](https://www.smartmontools.org/) | provides `drivedb.h` with model-specific attribute names and formats; `smartctl` also serves as a fallback if the native query fails |

Install both with Homebrew in one step:

```bash
smartdisk install
```

Without smartmontools, smartdisk uses a built-in table of the common SMART attributes.

## Build

```bash
go build -o smartdisk .
go test ./...
```

Optionally put it on your `PATH`:

```bash
sudo cp smartdisk /usr/local/bin/
```

## Usage

| Command | What it does |
|---|---|
| `smartdisk` | Numbered disk list; choose by number (several separated by spaces, Enter = all) |
| `smartdisk list` | Short overview: device, size, type, connection, model |
| `smartdisk info disk4` | Detailed report for one disk (also `disk4s2`, `/dev/disk4`) |
| `smartdisk check` | One line per disk; the exit code is the worst rating (for scripts and cron, see below) |
| `smartdisk watch` | Check every 30 minutes and report disks that get worse (see below) |
| `sudo smartdisk test` | Read test with an interactive disk list |
| `sudo smartdisk test disk4` | Read test: 4 GiB at start/end + 120 samples of 128 MiB |
| `sudo smartdisk test disk4 -full` | Read the entire surface (12 TB HDD ≈ 17 h) |
| `sudo smartdisk bench disk4` | Speed: sequential and random 4K read and write (see below) |
| `sudo smartdisk inspect disk4` | Used-drive check: surface, SMART, short self-test and cloud history, with advice (see below) |
| `sudo smartdisk rescue disk4 /Volumes/Backup/disk4.img` | Copy a failing disk to an image, readable parts first (see below) |
| `smartdisk format disk6 -fs exfat -name Untitled` | Erase an external disk into one volume: `exfat`, `apfs`, `hfs` (Mac OS Extended) or `fat32` (like Disk Utility's Erase) |
| `sudo smartdisk wipe disk6 -o cert.pdf` | Erase a disk securely and write an erasure certificate (see below) |
| `sudo smartdisk capacity disk6` | Find out how much a USB stick or memory card really stores – erases it (see below) |
| `sudo smartdisk repair disk4` | Rewrite the sectors the drive cannot read, so it replaces them (see below) |
| `sudo smartdisk usb disk12` | SMART directly over USB (experimental, see below) |
| `smartdisk selftest disk4` | Run the drive's short self-test (≈ 2 min) and show the result (USB disks: with `sudo`) |
| `smartdisk selftest disk4 -extended` | Start the extended self-test (whole surface); `-wait` waits, `-status` shows progress, `-abort` stops it (USB) |
| `smartdisk pdf` | Export the report as a PDF (disk list, or `smartdisk pdf disk0 disk12`) |
| `sudo smartdisk pdf -usb` | PDF including SMART of USB disks read over USB |
| `smartdisk pdf -cloud` | PDF whose reports are also stored in the cloud; the report ID is printed in the PDF |
| `smartdisk upload` | Store reports in the HostAtlas SmartDisk Cloud (`-usb` for USB disks, `-y` skips the prompt) |
| `smartdisk pdf -from report.json` / `smartdisk upload -from report.json` | PDF of a saved report / upload it byte for byte (see below) |
| `smartdisk lookup HA-XXXXX-XXXXX` | Show a stored report |
| `smartdisk lookup HD-XXXXX-XXXXX` | Show the report history of a drive (by drive ID) |
| `smartdisk lookup "<model>" <serial>` | Show the report history of a drive (by model and serial) |
| `smartdisk install` | Install smartmontools and libusb with Homebrew (`-y` skips the prompt) |
| `smartdisk update` | Update to the latest release (signature-verified); `-check` only checks |
| `smartdisk --info` | Version, copyright, system, component status and disks |

Options for `test`: `-samples N`, `-chunk MiB`, `-seq GiB`, `-slow ms` (threshold for a “slow read”, default 500).
The test is **read-only**, never writes to the disk and can be stopped with Ctrl-C (a partial result is shown).

After the read test smartdisk asks whether to upload its result together with the drive's SMART data
to the cloud (SMART is only read after a yes – USB disks are briefly ejected for it).

Self-tests are run by the drive itself and change no data. macOS does not allow programs to start
self-tests on NVMe SSDs; on internal SATA drives a running test cannot be aborted.

Options for `pdf`: `-o file.pdf` (default `smartdisk-report-<host>-<date>.pdf` in the current directory),
`-usb` (read SMART of USB disks over USB; needs sudo and libusb, briefly ejects them).

Without a disk argument, smartdisk shows an interactive list. If the output is redirected
(pipe, script), `smartdisk` prints the report for all disks instead.

### Machine-readable output (`--json`)

`list`, `info`, `usb`, `test`, `inspect`, `bench`, `rescue`, `repair`, `capacity`, `format`, `wipe`, `selftest` and `upload -from` accept `--json` – the interface the macOS app uses,
and handy for scripts. JSON mode never prompts (no picker, no upload question) and keeps the
exit codes (3 = BAD, 4 = CAUTION, 130 = interrupted).

```bash
smartdisk list --json                       # {"schema":1,"disks":[…]}
smartdisk info --json disk0                 # {"schema":1,"reports":[…]}
sudo smartdisk usb --json disk4             # one event per line: step …, result
sudo smartdisk test --json disk4 -full      # progress … (≤ 4 per second), result
sudo smartdisk rescue --json disk4 /Volumes/Backup/disk4.img   # step, progress …, result
```

Every report in `info --json` (and in the results of `usb` and `selftest`) carries `capture`: the
complete report file – the cloud upload format with the unmodified sectors – as a string. Saved as
a `.json` file, it can be turned into a PDF later or uploaded, without reading the disk again (a USB
disk is not ejected again):

```bash
smartdisk pdf -from report.json -o report.pdf     # decodes the sectors again, exactly as read
smartdisk upload -from report.json                # uploads the file byte for byte
smartdisk upload --json -from report.json         # {"schema":1,"id":"HA-…","state":"stored",…}
```

Long-running commands write newline-delimited events (`step`, `progress`, then `result` or
`error`). The format is versioned (`"schema": 1`); fields are only ever added. The types are
documented in [`internal/api`](internal/api/api.go).

### Checking from scripts (`check`, `watch`)

`smartdisk check` prints one line per disk and exits with the worst rating – `0` GOOD, `4` CAUTION,
`3` BAD. Disks without SMART data are listed as UNKNOWN and do not change the exit code. `-q`
prints only disks that are not GOOD, so a cron job stays silent while everything is fine:

```bash
smartdisk check -q || echo "a disk needs attention"
```

`smartdisk watch` checks again and again (`-every 30m`, at least 1 minute) and prints a line when
a disk gets worse: a lower rating, more reallocated, pending or uncorrectable sectors, transfer
or media errors, or a temperature at its limit (55 °C for hard disks, 70 °C otherwise, or the
drive's own lower maximum). Improvements are not reported. `-exec` runs a command with `sh` for
each such disk, with the disk, its name and what changed as `$1`, `$2` and `$3`:

```bash
smartdisk watch -exec 'osascript -e "display notification \"$3\" with title \"$2\""'
```

Both read SMART the macOS way. With `-usb` (and `sudo`), USB disks that support it are read over
USB instead – that briefly ejects them on every check.

## HostAtlas SmartDisk Cloud

Reports can be stored in the HostAtlas SmartDisk Cloud – an **open database** at
<https://smartdisk.cloud> – for example to document the condition of a
drive before selling or after buying it. Anyone can look up a report or a drive there.

- **Unmodified:** the upload contains the drive identity, the evaluated values and the
  **unmodified data sectors** exactly as the drive returned them (ATA IDENTIFY/SMART sectors or
  NVMe identify data and health log; with smartctl as source its original JSON). The cloud stores
  the upload byte for byte; its SHA-256 is checked by smartdisk after the upload and shown in the
  report and on the verification page.
- **Report ID:** every upload gets a random ID such as `HA-7K3FQ-9Q2MD`.
- **Drive ID:** every physical drive gets a stable ID such as `HD-JJ22R-CCQMN`, computed
  automatically from its model and serial number (SHA-256, case and extra spaces ignored). All
  reports of the same drive – uploaded over years, by anyone – are grouped under it. smartdisk
  shows the drive ID in every report; nothing has to be entered.
- `smartdisk pdf -cloud` prints both IDs in the PDF together with the verification URLs.
- **Searchable:** on the website by report ID, drive ID, or model + serial number; on the command
  line with `smartdisk lookup`.
- **Limit:** at most 2 new reports per drive within 24 hours (plus 30 uploads per minute per IP).
  When the limit is reached, smartdisk shows the latest stored report of the drive instead.
- **Tamper detection:** if a new report has fewer power-on hours, power cycles or reallocated
  sectors than an earlier one of the same drive, or a different capacity, it is flagged – a typical
  sign of SMART data that was reset.
- **Read test and self-test:** uploads can include the read test result (asked after `smartdisk test`)
  and always include the drive's last self-test; the report page shows both, the drive history
  shows the read test result per report.
- **Asked after every check:** after an interactive check (`smartdisk`, `smartdisk info`, `sudo smartdisk usb`,
  `smartdisk selftest`, `sudo smartdisk test`)
  smartdisk briefly explains the cloud and asks whether to upload the check; the default answer is no.
  Set `SMARTDISK_NO_UPLOAD_PROMPT=1` to switch the question off.
- **Privacy:** uploads only happen on explicit request (the question above, `upload`, `pdf -cloud`);
  `upload` shows what will be sent and asks first. No host name, user name or file information is sent – only the
  smartdisk and macOS version.
- **Idempotent:** uploading identical data again returns the existing ID.

Configuration:

| Variable | Meaning |
|---|---|
| `SMARTDISK_CLOUD_URL` | Cloud endpoint (default: `https://smartdisk.cloud`) |
| `SMARTDISK_NO_UPLOAD_PROMPT` | Set to any value to skip the upload question after a check |

The backend is a Cloudflare Worker with D1 (searchable index) and R2 (unmodified report bodies);
it is maintained in a separate repository.

## Releases

Pushing a tag `v*` runs [.github/workflows/release.yml](.github/workflows/release.yml) on a macOS
runner:

1. tests, then GoReleaser builds `smartdisk-darwin-amd64` and `smartdisk-darwin-arm64` (cgo),
2. `checksums.txt` is signed with Ed25519 (`tools/signrelease`, key in the secret
   `SMARTDISK_SIGNING_KEY`, public key in [internal/update/release.pub](internal/update/release.pub)),
3. `tools/releaselayout` assembles the bucket layout, the signature is verified and the binaries
   are smoke-tested,
4. `scripts/publish-r2.sh` uploads to the R2 bucket `smartdisk-releases`
   (<https://releases.smartdisk.io>). A published version is never overwritten.

Bucket layout:

```
install.sh
version.json                 # manifest of the latest release
latest/                      # always the newest release
  smartdisk-darwin-amd64
  smartdisk-darwin-arm64
  checksums.txt
  checksums.txt.sig
  version.json
v0.4.0/                      # one immutable folder per release, same files
  …
```

Verify a download yourself:

```bash
curl -fsSLO https://releases.smartdisk.io/latest/checksums.txt
curl -fsSLO https://releases.smartdisk.io/latest/checksums.txt.sig
go run ./tools/signrelease verify -pub internal/update/release.pub -in checksums.txt -sig checksums.txt.sig
```

Local dry run: `goreleaser release --snapshot --clean` (needs `SMARTDISK_SIGNING_KEY`), then
`go run ./tools/releaselayout` and `DRY_RUN=1 R2_ACCOUNT_ID=x R2_BUCKET=smartdisk-releases sh scripts/publish-r2.sh`.

### Exit codes

`0` GOOD · `3` BAD / read errors / unreadable sectors in a rescue · `4` CAUTION · `1` error · `2` invalid usage · `130` test or rescue stopped

## Where the data comes from

| Disk | Path |
|---|---|
| Internal SSD, NVMe, SATA on Apple's driver | IOKit: `IONVMeSMARTInterface` / `IOATASMARTInterface` (no root needed) |
| USB hard disk | `sudo smartdisk usb`: own USB/SAT path via libusb (see below) |
| Linux: SATA and USB disks (`sdX`) | SG_IO ioctl with ATA PASS-THROUGH (16) – the kernel passes it to SAT bridges, so USB disks need no extra step; Realtek USB-to-NVMe adapters through Realtek's pass-through |
| Linux: NVMe (`nvmeXnY`) | NVMe admin ioctl: Identify Controller and the SMART / Health log |
| Fallback | `smartctl`, if installed and the native query fails |

The **Data source** line of each report shows which path was used.

## Cross-checks against reset or tampered SMART data

Used drives are sometimes sold with SMART values reset to zero. smartdisk therefore reads
independent records from the drive and compares them:

| Source | Contents | Available via |
|---|---|---|
| SMART attributes | power-on hours (09), power cycles (0C), defects … | IOKit, USB |
| ATA Device Statistics (log 0x04) | power-on hours, power cycles, data read/written, highest/lowest temperature, rated max temperature, error counters, SSD endurance | IOKit (SMART READ LOG), USB (READ LOG EXT) |
| Seagate FARM (log 0xA6) | true power-on hours, power cycles, serial number, date of assembly, SMR/CMR | USB (READ LOG EXT) |

The report shows **Hours cross-check** (`✓ consistent` or `✗ mismatch`). If Device Statistics or
FARM show clearly more hours (more than 48 h and 10 %) or power cycles than SMART, or the FARM
serial number differs, the drive is rated **CAUTION** and the cloud flags the report
(`smart_hours_mismatch`).

Further information in the report:

- **Recording:** SMR or CMR (from FARM or the smartmontools drive database); SMR adds a note about RAID/NAS use.
- **Known issues:** firmware warnings from the drive database for the exact model/firmware.
- **Usage:** hours per power-on, e.g. “≈ 4.9 h per power-on – regular desktop or external-drive use”;
  a note above 300,000 head load cycles.
- **Lifetime temperature:** highest and lowest temperature ever recorded (Device Statistics).
- **NVMe:** minutes above warning/critical temperature, thermal throttling, extra temperature sensors.
- **Enclosure:** a note when a USB enclosure reports a different serial number than the drive inside.

## Health rating

Modelled on CrystalDiskInfo:

- **BAD**: SMART overall status failed, an attribute is *currently* at or below the vendor threshold,
  or an NVMe critical warning is set.
- **CAUTION**: raw value > 0 for 05 (reallocated sectors), C5 (pending sectors) or C6 (uncorrectable);
  an attribute was below its threshold *in the past*; last self-test failed; NVMe media errors;
  ≥ 90 % of the SSD's rated endurance used.
- **Notes** (do not change the rating): interface CRC errors (usually cable/adapter), spin-up retries,
  error-log entries, high temperature.

The read test is rated separately: read errors → BAD; individual very slow reads or sudden
speed dips → CAUTION. The normal, gradual slowdown of an HDD from the outer to the inner
tracks is not treated as a problem. Speed dips are only evaluated on HDDs – SSD read speed
varies normally (empty areas read faster).

## Rescuing a failing disk (`smartdisk rescue`)

`sudo smartdisk rescue <disk> <image file>` copies a disk that is failing to an image file on
another disk, the way [GNU ddrescue](https://www.gnu.org/software/ddrescue/) does – it gets as
much data off as possible before the disk gives up completely. The disk is only read.

1. **Copy:** forward in 1 MiB blocks. After a failed block it jumps ahead, twice as far after
   each further failure (at most 1 % of the disk), so one damaged area does not hold up the rest.
2. **Reverse:** what was skipped, back to front.
3. **Scrape:** the failed blocks sector by sector – every readable sector is saved.
4. **Retry:** the unreadable sectors once more (`-retries N`, default 1).

Unreadable sectors stay zeros in the image. Where the rescue stands is saved every 30 seconds in
`<image>.map`, in GNU ddrescue's mapfile format: Ctrl-C stops, the same command continues where it
stopped (and `ddrescue` can continue it too). The disk's volumes are unmounted for the rescue so
nothing changes while it is copied, and mounted again afterwards.

smartdisk refuses an image on the disk being rescued (APFS volumes are traced back to their
physical disk), an image without enough free space, and an existing image without its map. The
image (mode 0600 – it holds everything on the disk) and the map belong to the user who ran sudo;
they are only written as plain files – a symbolic or hard link in their place is refused or replaced.
Open the image read-only with `hdiutil attach -readonly -imagekey diskimage-class=CRawDiskImage <image>`
and copy the files off.

## Checking a used drive (`smartdisk inspect`)

`sudo smartdisk inspect <disk>` runs everything worth knowing before buying – or keeping – a used
drive, and nothing is written to it:

1. **Surface** – the default read test (4 GiB at the start and the end, 120 samples).
2. **SMART** – the health rating, and the cross-checks against reset values (see above). USB disks
   are read over USB.
3. **Self-test** – the drive's short self-test (about 2 minutes; not possible on NVMe SSDs and
   behind USB-to-NVMe adapters). `-no-selftest` skips it.
4. **History** – the drive's earlier reports in the SmartDisk Cloud, looked up by model and serial
   number (nothing is stored). Fewer power-on hours than an earlier report means the SMART values
   were reset. `-no-cloud` skips it.

The advice: **recommended** (nothing speaks against it), **caution** (a warning – worth a closer
look or a lower price), **avoid** (failing, or its SMART values were reset) or **unknown** (no SMART).
Exit codes: `0` recommended, `4` caution, `3` avoid, `1` unknown. Afterwards smartdisk offers to
store the check with its read test in the cloud, so the next buyer can see it.

## Benchmark (`smartdisk bench`)

`sudo smartdisk bench <disk>` measures four things, one request at a time (queue depth 1, like
real-world copying and opening files), 5 seconds each (`-seconds N`, 1–60):

| Test | Block | Where |
|---|---|---|
| Sequential read | 1 MiB | the raw disk – read-only |
| Random read 4K | 4 KiB at random positions | the raw disk – read-only |
| Sequential write | 1 MiB | a test file on a mounted volume of the disk |
| Random write 4K | 4 KiB | inside that test file |

No data on the disk is touched: the writes go to a hidden test file (a quarter of the free space,
at most 1 GiB) on the volume with the most free space, written past macOS's cache with random
data – so compressing SSDs cannot cheat – and removed afterwards. Without a mounted volume, or with
`-no-write`, only the read tests run. For USB disks smartdisk says when the connection, not the
drive, sets the speed (e.g. a fast SSD on a USB 2.0 port).

## Erasing securely (`smartdisk wipe`)

`sudo smartdisk wipe <disk>` erases a disk before it is sold or given away, and documents it:

1. **Overwrites every sector once with zeros** – NIST SP 800-88 “Clear” for hard disks; more
   passes do not add anything on today's drives.
2. **Reads back** the first and last MiB and 1,000 random spots (`-verify full`: everything) and
   keeps a SHA-256 over all bytes read; any spot that is not zero or cannot be read is a problem.
3. Formats the disk as exFAT (`-no-format` leaves it empty).
4. Writes an **erasure certificate**: drive (model and serial from SMART, else the USB serial
   number), capacity, media, method, how it was checked, start and end, result. `-o cert.pdf`
   writes it as a PDF, `-save cert.json` keeps the JSON – `smartdisk pdf -from cert.json` turns
   it into a PDF later, `smartdisk upload -from cert.json` stores it in the SmartDisk Cloud
   (certificate ID `HE-…`, a page at `/e/<id>`, listed with the drive's reports; `pdf -from
   cert.json -cloud` does both).

The certificate documents what SmartDisk wrote and what the drive returned – it is not an
independent guarantee, and it says so. For SSDs, USB sticks and memory cards it also says that
overwriting cannot reach the spare cells their controller hides.

Nothing that takes a disk from macOS – `usb`, `selftest` over USB, `rescue`, `repair`, `wipe`,
`format`, `capacity` – runs on the disk smartdisk itself runs from: macOS would stop it the moment
its volume went away.

Every command that erases a whole disk – `wipe`, `format`, `capacity` – refuses internal disks and
the disk of the running system, needs the disk ID as confirmation and lists the volumes that are
lost. A disk that starts a Mac or holds Time Machine backups needs `-important` as well; in a
terminal smartdisk asks for a volume's name a second time.

## Counterfeit sticks and cards (`smartdisk capacity`)

Counterfeit USB sticks and memory cards report more than they store: writes beyond the real size
are lost, or wrap around and overwrite the start – files seem to copy fine and are broken later.
`sudo smartdisk capacity <disk>` finds out, the way H2testw and F3 do:

1. Refuses internal disks and the disk of the running system; needs the disk ID as confirmation
   (typed, or `-confirm <disk>`). **Everything on the disk is erased.**
2. Writes every 512-byte sector with a stamp – a marker, this run's random seed and the sector's
   own position – and pseudo-random data derived from both, so a controller cannot compress it.
3. Reads everything back. A sector with its own stamp is real storage; one with *another*
   sector's stamp was overwritten by a wrapped write (the distance shows the real size);
   anything else is lost. The sectors that read back correctly are the real capacity.
4. Formats the disk as exFAT (`-no-format` leaves it empty) – a counterfeit one only up to where
   it really stores, so it can be used without losing data; the rest stays unused.

The result is documented as SmartDisk read it back: reported size, real size, overwritten and lost
bytes, first problem. A full test writes and reads the whole disk once each – a 32 GB stick on
USB 2 takes about an hour.

## Repairing unreadable sectors (`smartdisk repair`)

A sector a drive cannot read is *pending* (SMART attribute 197): the drive waits for it to be
written, then finds it fine again or replaces it with a spare. Its contents are lost either way.
`sudo smartdisk repair <disk>` gets that done – it writes only to sectors that cannot be read:

1. Checks first: the disk must not hold the running system, and the repair must be confirmed
   (typing the disk ID, or `-confirm <disk>` for scripts and the app).
2. Unmounts the disk's volumes – nothing else may write meanwhile – and mounts them again at
   the end.
3. Reads the disk (or only `-range START:END`, in bytes, repeatable) in 1 MiB steps. A failed
   read is checked again in 4 KiB units; a unit that reads on one of three further tries is
   left alone and reported as weak.
4. Only a unit that keeps failing is written: its unreadable 512-byte sectors as zeros, its
   readable ones with their own contents. Then it is read back.
5. Shows the drive's pending and reallocated counts before and after.

Readable data is never changed. A file that lay on a rewritten sector has zeros there – it was
damaged already. More than 1000 such places stop the repair: such a disk needs a
[rescue copy](#rescuing-a-failing-disk-smartdisk-rescue), not repairs. Copy important data off
first either way: a disk with unreadable sectors may fail completely.

## Linux

The Linux build is one static binary (no cgo, no libraries). Everything works as on the Mac,
with these differences:

- **Root.** Reading SMART goes through the kernel's SG_IO and NVMe ioctls, which need root:
  `sudo smartdisk`. Without root the list still shows the disks.
- **USB disks** are read like internal ones – the kernel passes ATA PASS-THROUGH to SAT bridges,
  so nothing is ejected and libusb is not needed. `smartdisk usb` does the same.
- **Disk names** are the kernel's: `sda`, `nvme0n1`, `mmcblk0`; partitions (`sda1`, `nvme0n1p2`)
  select their disk.
- **Raw I/O** (read test, bench, rescue, repair, wipe, capacity) uses `O_DIRECT`, so the page cache
  does not flatter the speeds. Writing opens the disk exclusively: the kernel refuses while a file
  system on it is mounted.
- **Formatting** (`format`, `wipe`, `capacity`) creates one MBR partition with exFAT
  (`mkfs.exfat`, package exfatprogs) or FAT32 (`mkfs.vfat`, dosfstools); APFS and Mac OS Extended
  are Mac-only. Unmounted volumes are mounted back where they were.
- **Self-tests** run on SATA and USB-SATA drives and can be aborted on internal drives too; NVMe
  self-tests are not supported yet.
- Disks holding `/`, `/boot`, `/boot/efi` or `/usr` (also through LVM, LUKS or RAID) count as the
  system disk and are refused for erasing, like a Mac's startup disk.
- `smartdisk install` names the distribution packages instead of using Homebrew.

## SMART over USB (`smartdisk usb`, experimental)

macOS only offers SMART through Apple's own interfaces for internal or directly attached
SATA and NVMe drives. The USB mass-storage driver does not pass SMART commands through,
which is why `smartctl` cannot read USB enclosures on a Mac (it can on Linux/Windows).
`smartdisk info` therefore only shows vendor, USB ID, serial number and USB speed from
the IORegistry for USB disks.

`sudo smartdisk usb <disk>` works around this without a kernel extension:

1. Cleanly unmount the disk (`diskutil unmountDisk`) – aborts if the disk is in use.
2. Detach the macOS driver via libusb (requires root) and select the adapter's Bulk-Only
   setting – macOS drives UAS-capable adapters (e.g. ASMedia ASM1051/1053) in their UAS
   setting, and Bulk-Only commands sent there hang the adapter.
3. Speak USB Bulk-Only Transport directly and wrap ATA commands in SCSI
   *ATA PASS-THROUGH (16)* (SAT). Only **read commands** are sent: IDENTIFY DEVICE,
   SMART READ DATA, SMART READ THRESHOLDS, SMART READ LOG (self-test and error log).
   Behind a Realtek USB-to-NVMe adapter it uses Realtek's NVMe pass-through instead
   (vendor SCSI command `0xE4`, smartmontools' `-d sntrealtek`): IDENTIFY CONTROLLER and
   the SMART / Health log.
4. Hand the disk back to macOS – also on errors or Ctrl-C; macOS remounts it.

Attribute names and raw-value formats (e.g. power-on time stored in minutes on some models)
are read at runtime from the `drivedb.h` of the installed smartmontools.

Tested with: WD Elements 12 TB (`1058:25a3`, WDC WD120EDBZ). Works with USB-to-SATA adapters
that support Bulk-Only and SAT (most current hard-disk enclosures). Realtek RTL9210 / RTL9220
USB-to-NVMe adapters are supported following smartmontools' implementation and tested against
an emulated adapter, not yet against real hardware; self-tests cannot be started through them.
**Not supported yet:** UAS-only adapters and other USB-to-NVMe adapters (e.g. JMicron JMS583,
ASMedia ASM2362) – each needs its own vendor-specific commands.

## Source layout

`main.go` only wires the real system (`platform_darwin.go` / `platform_linux.go`) into `internal/cli`; everything else lives in small,
separately tested packages under `internal/`:

| Package | Contents |
|---|---|
| `cli` | Commands, dispatch, interactive picker, prompts (platform, cloud and clock injected) |
| `macos` | `diskutil`/`ioreg` parsing, IOKit SMART (cgo), libusb binding (`dlopen`), smartctl fallback |
| `linux` | sysfs disks and volumes, mount table, SG_IO and NVMe ioctls, O_DIRECT I/O, mkfs-based formatting |
| `sat` | SMART over USB: Bulk-Only Transport and ATA PASS-THROUGH (16); `sat/sattest` emulates an adapter |
| `ata` | IDENTIFY, SMART data/threshold/log decoding, Device Statistics, Seagate FARM |
| `nvme` | NVMe identify and health log decoding |
| `smart` | Common data model (smartctl's JSON layout) |
| `drivedb` | Attribute definitions and USB bridge types from smartmontools' `drivedb.h` |
| `health` | GOOD / CAUTION / BAD rating and cross-checks |
| `watch` | What got worse between two readings (`check` / `watch`) |
| `report` | Terminal output (golden-file tested) |
| `readtest` | Read-test engine on `io.ReaderAt` with an injected clock |
| `rescue` | Rescue engine (ddrescue-style passes) and the ddrescue mapfile format |
| `repair` | Rewriting unreadable sectors, and only those |
| `capacity` | Counterfeit test: stamped write, read back, real capacity |
| `wipe` | Overwrite with zeros, check by reading back (sampled or full) |
| `selftest` | Drive self-tests: start, progress, abort, result |
| `inspect` | Advice on a used drive from the results of all checks |
| `bench` | Sequential and random 4K read and write at queue depth 1 |
| `pdf` | Small built-in PDF writer |
| `cloud` | Cloud payload, upload, lookup |
| `driveid` | Stable drive IDs (test vectors shared with the cloud backend) |
| `update` | `smartdisk update` (signature-verified) and the daily update hint |
| `disk`, `plist`, `term` | Disk model, XML plist parser, terminal helpers |

| Path | Contents |
|---|---|
| `tools/signrelease` | Ed25519 key generation, signing and verification of release checksums |
| `tools/releaselayout` | Builds the release bucket layout and `version.json` |
| `scripts/` | `install.sh` and the R2 upload script |
| `.goreleaser.yml`, `.github/workflows/` | Release build and CI |

Run the tests with `go test ./...`. [TESTING.md](TESTING.md) describes the automated checks
(lint, race detector, coverage gate, fuzzing, download counter Worker tests) and the hardware checklist used
before each release.

## Third-party software

smartdisk contains no code from smartmontools (GPL-2.0): `drivedb.h` is only read as data at
runtime, and `smartctl` is at most called as a separate program. The USB and ATA protocols
are implemented from the open standards (USB Mass Storage Bulk-Only Transport, T10 SAT,
ATA/ACS). libusb (LGPL-2.1) is loaded dynamically at runtime and is not bundled.

## License

Copyright (c) 2026 HostAtlas Technologies LLC.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this software
except in compliance with the License. See [LICENSE](LICENSE) for the full text and
[NOTICE](NOTICE) for attribution notices. Unless required by applicable law or agreed to in
writing, the software is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF
ANY KIND, either express or implied.

"HostAtlas" and "SmartDisk" are names of HostAtlas Technologies LLC; the license does not grant
permission to use them (Apache-2.0, section 6). The HostAtlas SmartDisk Cloud service at
smartdisk.cloud is not part of this repository and is not covered by this license.
