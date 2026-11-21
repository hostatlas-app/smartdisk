// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

// Package cli is the smartdisk command line. Everything it touches – the
// terminal, the platform, the cloud, the release bucket, the clock – is
// injected through App, so every command is tested end to end with fakes.
package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/drivedb"
	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/sat"
	"github.com/hostatlas-app/smartdisk/internal/smart"
	"github.com/hostatlas-app/smartdisk/internal/term"
	"github.com/hostatlas-app/smartdisk/internal/update"
)

// Copyright is printed by --version, --help and --info.
const Copyright = "Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved."

// RawDevice is an opened raw disk for the read test.
type RawDevice interface {
	io.ReaderAt
	io.Closer
}

// RawWritable is a raw device opened for writing.
type RawWritable interface {
	io.ReaderAt
	io.WriterAt
	io.Closer
}

// Component is one line of the --info component list.
type Component struct {
	Name, Status, Detail string
	OK                   bool
}

// Location is where a file would be stored.
type Location struct {
	Disks []string // physical whole disks holding the volume ("disk0"); none for network volumes
	Free  int64    // bytes available
}

// SystemInfo describes the computer for --info and the PDF header.
type SystemInfo struct {
	OS       string // "macOS 26.1 (25B78)"
	Kernel   string
	Hardware string // "Mac16,1 · Apple M4"
	Hostname string
}

// System is the platform: disks, SMART access and system details.
type System interface {
	ListDisks(ctx context.Context) ([]*disk.Disk, error)
	GetDisk(ctx context.Context, id string) (*disk.Disk, error)
	// ReadSMART reads SMART data the operating system's way (no USB pass-through).
	ReadSMART(ctx context.Context, d *disk.Disk) (*smart.Data, error)
	// StartSelfTest starts or aborts a self-test the operating system's way.
	StartSelfTest(d *disk.Disk, sub byte) error
	// USBReady reports whether SMART over USB is possible at all (libusb).
	USBReady() error
	// USBSession takes the USB disk from the OS, runs fn and hands it back.
	USBSession(d *disk.Disk, logf func(string, ...any), fn func(*sat.Device) error) error
	OpenRaw(d *disk.Disk) (RawDevice, error)
	// OpenRawWrite opens the raw device for reading and writing (repair, capacity).
	OpenRawWrite(d *disk.Disk) (RawWritable, error)
	// CreateScratch creates the benchmark's test file in dir, written past the
	// system's cache; closing it removes it.
	CreateScratch(dir string) (RawWritable, error)
	// Format erases a disk into one volume.
	Format(id string, spec disk.FormatSpec) error
	// DiskVolumes lists the volumes on a whole disk.
	DiskVolumes(ctx context.Context, id string) ([]disk.Volume, error)
	// Volumes unmounts and mounts the volumes of a disk.
	Volumes() sat.Volumes
	// Location tells on which physical disks a directory lies and how much space is free there.
	Location(ctx context.Context, dir string) (Location, error)
	Info() SystemInfo
	Components(db *drivedb.DB) []Component
	// Brew returns the Homebrew executable or "".
	Brew() string
}

// App is one invocation of smartdisk.
type App struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Style          term.Style // colors (stdout and stderr share the decision, like before)
	Interactive    bool       // stdin and stdout are terminals
	StderrTTY      bool       // progress lines and the update hint go to a terminal
	Prog           string     // os.Args[0], for "sudo <prog> …" hints
	Euid           int
	Getenv         func(string) string
	Executable     func() (string, error)
	Now            func() time.Time
	// Wait sleeps between watch rounds (nil = a real timer).
	Wait func(ctx context.Context, d time.Duration) error

	Sys    System
	DB     func() *drivedb.DB // loaded lazily
	Cloud  *cloud.Client
	Update *update.Updater
	// UpdateStatePath is the cache file of the daily update check ("" = none).
	UpdateStatePath string
	// Run runs a command attached to the terminal (sudo re-run, brew, sudo install).
	Run func(name string, args ...string) error
	// Output runs a command and returns its standard output (brew list).
	Output func(name string, args ...string) ([]byte, error)

	Version, Commit, Date string
	GOOS, GOARCH          string

	in *bufio.Reader
	db *drivedb.DB
}

func (a *App) out() report.Printer { return report.Printer{W: a.Stdout, Style: a.Style} }

func (a *App) paint(code, s string) string { return a.Style.Paint(code, s) }

func (a *App) printf(format string, v ...any) { fmt.Fprintf(a.Stdout, format, v...) }

func (a *App) println(v ...any) { fmt.Fprintln(a.Stdout, v...) }

func (a *App) errorf(format string, v ...any) { fmt.Fprintf(a.Stderr, format, v...) }

func (a *App) errorln(v ...any) { fmt.Fprintln(a.Stderr, v...) }

// fail prints "Error: …" and returns exit code 1.
func (a *App) fail(err error) int {
	a.errorln("Error:", err)
	return 1
}

func (a *App) drivedb() *drivedb.DB {
	if a.db == nil {
		a.db = a.DB()
	}
	return a.db
}

// readLine reads one answer from stdin. All prompts share one buffered
// reader, so nothing typed ahead is lost between questions.
func (a *App) readLine() (string, error) {
	if a.in == nil {
		a.in = bufio.NewReader(a.Stdin)
	}
	line, err := a.in.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// ask prints a question and reports the answer. For a [Y/n] question
// (def true) anything but n/no is yes; for [y/N] only y/yes is yes. End of
// input is always no.
func (a *App) ask(prompt string, def bool) bool {
	fmt.Fprint(a.Stdout, prompt)
	line, err := a.readLine()
	if err != nil {
		return false
	}
	line = strings.ToLower(line)
	if def {
		return line != "n" && line != "no"
	}
	return line == "y" || line == "yes"
}

func (a *App) root() bool { return a.Euid == 0 }

func (a *App) logf(format string, v ...any) {
	a.errorln(a.paint(term.Dim, "  "+fmt.Sprintf(format, v...)))
}

// VersionString adds commit and build date when the release build set them.
func (a *App) VersionString() string {
	v := a.Version
	if a.Commit != "" {
		v += " (" + a.Commit
		if a.Date != "" {
			v += ", " + a.Date
		}
		v += ")"
	}
	return v
}

func (a *App) usage() {
	a.errorf(`smartdisk %s – disk health check for macOS
%s

Usage:
  smartdisk                   choose disks from a list and show their report
                              (without a terminal: report for all disks)
  smartdisk list              short overview of all physical disks
  smartdisk info <disk>…      detailed report (e.g. smartdisk info disk4)
  sudo smartdisk test [<disk>] [-full]
                              surface read test (read-only)
  sudo smartdisk inspect [<disk>] [-no-selftest] [-no-cloud]
                              used-drive check: surface, SMART, short self-test and the
                              drive's cloud history, with advice (read-only)
  sudo smartdisk bench [<disk>] [-seconds N] [-no-write]
                              speed: sequential and random 4K read and write (writes
                              go to a test file that is removed afterwards)
  sudo smartdisk rescue <disk> <image file> [-retries N]
                              copy a failing disk to an image, readable parts
                              first (read-only; Ctrl-C stops, run again to continue)
  sudo smartdisk repair <disk> [-range START:END]… [-confirm <disk>]
                              rewrite sectors the drive cannot read, so it replaces
                              them (writes only those; their contents are lost)
  sudo smartdisk capacity <disk> [-confirm <disk>] [-no-format]
                              find out how much a USB stick or card really stores
                              (erases it, then formats the part that exists as exFAT)
  smartdisk format <disk> [-fs exfat|apfs|hfs|fat32] [-name NAME]
                              erase an external disk into one volume (like Disk Utility)
  sudo smartdisk wipe <disk> [-verify sample|full] [-o cert.pdf] [-save cert.json]
                              erase a disk securely: overwrite, check, erasure certificate
  smartdisk check [<disk>…] [-usb] [-q]
                              one line per disk; exit code 3 BAD, 4 CAUTION (for scripts)
  smartdisk watch [<disk>…] [-every 30m] [-usb] [-exec command]
                              check again and again, report disks that get worse
  smartdisk selftest [<disk>] [-extended] [-status]
                              run the drive's own self-test (USB disks: with sudo)
  sudo smartdisk usb [<disk>] read SMART directly over USB (experimental;
                              needs libusb, briefly ejects the disk)
  smartdisk pdf [<disk>…] [-o file.pdf] [-usb] [-cloud]
                              export the report as a PDF file; -cloud also stores
                              it in the HostAtlas SmartDisk Cloud and prints the report ID;
                              -from <report.json> renders a saved report instead
  smartdisk upload [<disk>…] [-usb] [-y]
                              store reports in the HostAtlas SmartDisk Cloud;
                              -from <report.json> uploads a saved report byte for byte
  smartdisk lookup <report-id> | <drive-id> | <model> <serial>
                              show a stored report or the history of a drive
  smartdisk install [smartmontools|libusb]
                              install the optional helpers with Homebrew
  smartdisk update [-check]   update to the latest release (signature-verified)
  smartdisk --info            version, system and component information
  smartdisk --help            this help

<disk> can be disk4, /dev/disk4 or a partition such as disk4s2.
Without <disk>, an interactive list lets you choose.

SMART data is read directly through macOS (IOKit) – no extra tools needed.
Optional: libusb for USB disks, smartmontools for the drive database.
Cloud endpoint: SMARTDISK_CLOUD_URL (default: the HostAtlas SmartDisk Cloud).
`, a.Version, Copyright)
}

// Main runs a command and then the daily update hint.
func (a *App) Main(ctx context.Context, args []string) int {
	code := a.Dispatch(ctx, args)
	if len(args) == 0 || (!isOneOf(args[0], "update", "--version", "-v", "version") && !hasJSONFlag(args[1:])) {
		a.updateHint(ctx)
	}
	return code
}

func isOneOf(s string, list ...string) bool {
	for _, x := range list {
		if s == x {
			return true
		}
	}
	return false
}

// Dispatch runs one command and returns the exit code: 0 ok, 1 error,
// 2 usage, 3 BAD, 4 CAUTION, 130 interrupted.
func (a *App) Dispatch(ctx context.Context, args []string) int {
	if len(args) == 0 {
		return a.cmdInfo(ctx, nil)
	}
	rest := args[1:]
	if hasJSONFlag(rest) {
		if code, ok := a.dispatchJSON(ctx, args[0], rest); ok {
			return code
		}
	}
	switch args[0] {
	case "list", "ls":
		return a.cmdList(ctx)
	case "info":
		return a.cmdInfo(ctx, rest)
	case "test":
		return a.cmdTest(ctx, rest)
	case "rescue":
		return a.cmdRescue(ctx, rest)
	case "usb":
		return a.cmdUSB(ctx, rest)
	case "pdf":
		return a.cmdPDF(ctx, rest)
	case "install":
		return a.cmdInstall(rest)
	case "selftest":
		return a.cmdSelftest(ctx, rest)
	case "upload":
		return a.cmdUpload(ctx, rest)
	case "lookup":
		return a.cmdLookup(ctx, rest)
	case "repair":
		return a.cmdRepair(ctx, rest)
	case "capacity":
		return a.cmdCapacity(ctx, rest)
	case "format":
		return a.cmdFormat(ctx, rest)
	case "wipe":
		return a.cmdWipe(ctx, rest)
	case "inspect":
		return a.cmdInspect(ctx, rest)
	case "bench":
		return a.cmdBench(ctx, rest)
	case "check":
		return a.cmdCheck(ctx, rest)
	case "watch":
		return a.cmdWatch(ctx, rest)
	case "update":
		return a.cmdUpdate(ctx, rest)
	case "--info", "-i", "about":
		return a.cmdAbout(ctx)
	case "-h", "--help", "help":
		a.usage()
		return 0
	case "-v", "--version", "version":
		a.printf("smartdisk %s\n%s\n", a.VersionString(), Copyright)
		return 0
	}
	if _, err := disk.NormalizeID(args[0]); err == nil {
		return a.cmdInfo(ctx, args)
	}
	a.errorf("Unknown command %q.\n\n", args[0])
	a.usage()
	return 2
}

// ExitCode maps a health level to the exit code.
func ExitCode(l health.Level) int {
	switch l {
	case health.Bad:
		return 3
	case health.Caution:
		return 4
	}
	return 0
}

// newFlags creates a flag set that writes its messages to stderr.
func (a *App) newFlags(name, usage string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fs.Usage = func() {
		a.errorln(usage)
		fs.PrintDefaults()
	}
	return fs
}

// parseInterspersed lets flags follow positional arguments (`test disk4 -full`).
// "--" ends flag parsing.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' {
			flags = append(flags, a)
			name := strings.TrimPrefix(a[1:], "-")
			if strings.Contains(name, "=") {
				continue
			}
			if f := fs.Lookup(name); f != nil {
				if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); (!ok || !bf.IsBoolFlag()) && i+1 < len(args) {
					i++
					flags = append(flags, args[i])
				}
			}
			continue
		}
		pos = append(pos, a)
	}
	return pos, fs.Parse(flags)
}

var errQuit = errors.New("canceled")
