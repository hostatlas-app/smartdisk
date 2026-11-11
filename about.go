// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
)

func cmdOutput(name string, args ...string) string {
	b, err := exec.Command(name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func macOSVersion() string {
	v := cmdOutput("sw_vers", "-productVersion")
	if v == "" {
		return runtime.GOOS
	}
	if b := cmdOutput("sw_vers", "-buildVersion"); b != "" {
		v += " (" + b + ")"
	}
	return "macOS " + v
}

func macModel() string {
	model := cmdOutput("sysctl", "-n", "hw.model")
	if cpu := cmdOutput("sysctl", "-n", "machdep.cpu.brand_string"); cpu != "" {
		model += " · " + cpu
	}
	return model
}

func findBrew() string {
	if p, err := exec.LookPath("brew"); err == nil {
		return p
	}
	for _, p := range []string{"/opt/homebrew/bin/brew", "/usr/local/bin/brew"} {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// cellarVersion derives a Homebrew package version from a symlinked path
// such as /opt/homebrew/lib/libusb-1.0.0.dylib → …/Cellar/libusb/1.0.30/….
func cellarVersion(p string) string {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return ""
	}
	parts := strings.Split(real, string(filepath.Separator))
	for i, part := range parts {
		if part == "Cellar" && i+2 < len(parts) {
			return parts[i+2]
		}
	}
	return ""
}

func firstExisting(paths []string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

var drivedbIDRe = regexp.MustCompile(`\$Id: drivedb\.h (\d+) (\S+)`)

func drivedbVersion(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for i := 0; i < 200 && sc.Scan(); i++ {
		if m := drivedbIDRe.FindStringSubmatch(sc.Text()); m != nil {
			return "r" + m[1] + ", " + m[2]
		}
	}
	return ""
}

type component struct {
	name, status, detail string
	ok                   bool
}

func components() []component {
	var cs []component
	cs = append(cs, component{"IOKit SMART", "built in", "NVMe and SATA – no extra software needed", true})

	if p := smartctlPath(); p != "" {
		ver := strings.TrimPrefix(strings.SplitN(cmdOutput(p, "--version"), "\n", 2)[0], "smartctl ")
		if i := strings.Index(ver, " ["); i > 0 {
			ver = ver[:i]
		}
		cs = append(cs, component{"smartctl", "installed", p + "  " + ver + "  (fallback)", true})
	} else {
		cs = append(cs, component{"smartctl", "not installed", "optional – smartdisk install smartmontools", false})
	}

	if p := firstExisting(drivedbPaths); p != "" {
		detail := p
		if v := drivedbVersion(p); v != "" {
			detail += "  (" + v + ")"
		}
		n := len(loadDriveDB().entries)
		cs = append(cs, component{"Drive database", fmt.Sprintf("%d models", n), detail, true})
	} else {
		cs = append(cs, component{"Drive database", "built-in table only", "optional – smartdisk install smartmontools", false})
	}

	if p := firstExisting(libusbPaths); p != "" {
		detail := p
		if v := cellarVersion(p); v != "" {
			detail += "  (" + v + ")"
		}
		st := "installed"
		if err := loadLibusb(); err != nil {
			st = "not loadable: " + err.Error()
		}
		cs = append(cs, component{"libusb", st, detail, st == "installed"})
	} else {
		cs = append(cs, component{"libusb", "not installed", "needed for `smartdisk usb` – smartdisk install libusb", false})
	}

	if b := findBrew(); b != "" {
		cs = append(cs, component{"Homebrew", "installed", b, true})
	} else {
		cs = append(cs, component{"Homebrew", "not installed", "only needed for `smartdisk install` – see https://brew.sh", false})
	}
	return cs
}

func cmdAbout() int {
	header("smartdisk " + version)
	row("Version", versionString())
	row("Description", "Disk health check for macOS – SMART, read test, SMART over USB")
	row("Copyright", copyright)
	exe, _ := os.Executable()
	row("Executable", exe)
	build := runtime.Version() + " · " + runtime.GOOS + "/" + runtime.GOARCH
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "CGO_ENABLED" && s.Value == "1" {
				build += " · cgo"
			}
		}
	}
	row("Built with", build)

	fmt.Fprintln(out)
	header("System")
	row("Operating system", macOSVersion())
	row("Kernel", cmdOutput("uname", "-r"))
	row("Hardware", macModel())
	host, _ := os.Hostname()
	row("Host name", host)
	priv := "normal user"
	if os.Geteuid() == 0 {
		priv = "root"
		if u := os.Getenv("SUDO_USER"); u != "" {
			priv += " (via sudo from " + u + ")"
		}
	}
	row("Running as", priv)

	fmt.Fprintln(out)
	header("Components")
	for _, c := range components() {
		mark := col(cGreen, "●")
		if !c.ok {
			mark = col(cDim, "○")
		}
		row(c.name, mark+" "+c.status)
		if c.detail != "" {
			fmt.Fprintf(out, "  %s%s\n", strings.Repeat(" ", labelW+2), col(cDim, c.detail))
		}
	}

	fmt.Fprintln(out)
	header("Disks")
	if disks, err := listDisks(); err != nil {
		row("Error", err.Error())
	} else {
		printList(disks, false)
	}
	fmt.Fprintln(out)
	return 0
}
