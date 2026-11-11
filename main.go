// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

// smartdisk – quick disk health check for macOS (CrystalDiskInfo-style).
//
// SMART data is read natively through IOKit (smartctl is an optional
// fallback); disk discovery and USB details come from diskutil and ioreg.
// USB disks: SAT pass-through via libusb (loaded at runtime).
package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

const copyright = "Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved."

// Set by the release build (-ldflags "-X main.version=… -X main.commit=… -X main.date=…").
var (
	version = "dev"
	commit  = ""
	date    = ""
)

func usage() {
	fmt.Fprintf(os.Stderr, `smartdisk %s – disk health check for macOS
%s

Usage:
  smartdisk                   choose disks from a list and show their report
                              (without a terminal: report for all disks)
  smartdisk list              short overview of all physical disks
  smartdisk info <disk>…      detailed report (e.g. smartdisk info disk4)
  sudo smartdisk test [<disk>] [-full]
                              surface read test (read-only)
  smartdisk selftest [<disk>] [-extended] [-status]
                              run the drive's own self-test (USB disks: with sudo)
  sudo smartdisk usb [<disk>] read SMART directly over USB (experimental;
                              needs libusb, briefly ejects the disk)
  smartdisk pdf [<disk>…] [-o file.pdf] [-usb] [-cloud]
                              export the report as a PDF file; -cloud also stores
                              it in the HostAtlas disk cloud and prints the report ID
  smartdisk upload [<disk>…] [-usb] [-y]
                              store reports in the HostAtlas disk cloud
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
Cloud endpoint: SMARTDISK_CLOUD_URL (default: the HostAtlas disk cloud).
`, version, copyright)
}

func main() {
	args := os.Args[1:]
	code := run(args)
	if len(args) == 0 || (args[0] != "update" && args[0] != "--version" && args[0] != "-v" && args[0] != "version") {
		updateHint()
	}
	os.Exit(code)
}

func run(args []string) int {
	if len(args) == 0 {
		return cmdInfo(nil)
	}
	switch args[0] {
	case "list", "ls":
		return cmdList()
	case "info":
		return cmdInfo(args[1:])
	case "test":
		return cmdTest(args[1:])
	case "usb":
		return cmdUSB(args[1:])
	case "pdf":
		return cmdPDF(args[1:])
	case "install":
		return cmdInstall(args[1:])
	case "selftest":
		return cmdSelftest(args[1:])
	case "upload":
		return cmdUpload(args[1:])
	case "lookup":
		return cmdLookup(args[1:])
	case "update":
		return cmdUpdate(args[1:])
	case "--info", "-i", "about":
		return cmdAbout()
	case "-h", "--help", "help":
		usage()
		return 0
	case "-v", "--version", "version":
		fmt.Printf("smartdisk %s\n%s\n", versionString(), copyright)
		return 0
	}
	if looksLikeDisk(args[0]) {
		return cmdInfo(args)
	}
	fmt.Fprintf(os.Stderr, "Unknown command %q.\n\n", args[0])
	usage()
	return 2
}

func cmdList() int {
	disks, err := listDisks()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	printList(disks, false)
	return 0
}

// selectDisks resolves explicit IDs, or shows the picker (interactive) /
// returns all disks (non-interactive) when none are given.
func selectDisks(ids []string, allowAll bool) ([]*Disk, error) {
	if len(ids) == 0 {
		if interactive() {
			return pickDisks(allowAll)
		}
		return listDisks()
	}
	var disks []*Disk
	for _, id := range ids {
		d, err := getDisk(id)
		if err != nil {
			return nil, err
		}
		disks = append(disks, d)
	}
	return disks, nil
}

func cmdInfo(ids []string) int {
	disks, err := selectDisks(ids, true)
	if errors.Is(err, errQuit) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	worst := LevelUnknown
	for _, d := range disks {
		s, serr := readSmart(d.ID)
		printReport(d, s, serr)
		if d.USB != nil && !s.hasSMART() && interactive() {
			offerUSBSMART(d) // the USB run asks about the upload itself
		} else {
			offerUpload(d, s)
		}
		if l := evaluate(s).Level; l > worst {
			worst = l
		}
	}
	return exitCode(worst)
}

func exitCode(l Level) int {
	switch l {
	case LevelBad:
		return 3
	case LevelCaution:
		return 4
	}
	return 0
}

// offerUSBSMART offers to read SMART of a USB disk right away. Without root it
// re-runs itself through sudo, so the user only has to enter the password.
func offerUSBSMART(d *Disk) {
	if why := usbSMARTUnsupported(d); why != "" {
		fmt.Println(col(cDim, "  "+why+"."))
		fmt.Println()
		return
	}
	if err := loadLibusb(); err != nil {
		fmt.Println(col(cDim, "  To read SMART over USB, install libusb first: smartdisk install libusb"))
		fmt.Println()
		return
	}
	fmt.Print(col(cBold, "Read SMART over USB now? The drive is briefly ejected. [Y/n] "))
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a == "n" || a == "no" {
		fmt.Println()
		return
	}
	fmt.Println()
	if os.Geteuid() == 0 {
		cmdUSB([]string{d.ID})
		return
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return
	}
	cmd := exec.Command("sudo", exe, "usb", d.ID)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			fmt.Fprintln(os.Stderr, "Error:", err)
		}
	}
}

// versionString adds commit and build date when the release build set them.
func versionString() string {
	v := version
	if commit != "" {
		v += " (" + commit
		if date != "" {
			v += ", " + date
		}
		v += ")"
	}
	return v
}
