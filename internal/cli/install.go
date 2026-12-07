// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/hostatlas-app/smartdisk/internal/term"
)

// OptionalPackages are the Homebrew formulae smartdisk can make use of.
var OptionalPackages = []struct{ Name, Purpose string }{
	{"smartmontools", "drive database (model-specific attribute formats) and smartctl fallback"},
	{"libusb", "SMART over USB (`smartdisk usb`)"},
}

// brewArgs builds a brew invocation. Homebrew refuses to run as root, so
// under sudo it is run as the invoking user.
func (a *App) brewArgs(brew string, args ...string) (string, []string, error) {
	if !a.root() {
		return brew, args, nil
	}
	user := a.Getenv("SUDO_USER")
	if user == "" || user == "root" {
		return "", nil, errors.New("Homebrew cannot run as root – please run `smartdisk install` without sudo") //nolint:staticcheck // ST1005: starts with a proper noun
	}
	return "sudo", append([]string{"-u", user, "-H", brew}, args...), nil
}

func (a *App) brewInstalled(brew, pkg string) (string, bool) {
	name, args, err := a.brewArgs(brew, "list", "--versions", pkg)
	if err != nil {
		return "", false
	}
	b, err := a.Output(name, args...)
	v := strings.TrimSpace(string(b))
	return strings.TrimPrefix(v, pkg+" "), err == nil && v != ""
}

// selectPackages maps the arguments to formulae (none = all).
func selectPackages(pos []string) (map[string]bool, error) {
	wanted := map[string]bool{}
	for _, p := range pos {
		switch p {
		case "all":
			for _, o := range OptionalPackages {
				wanted[o.Name] = true
			}
		case "smartmontools", "smartctl":
			wanted["smartmontools"] = true
		case "libusb":
			wanted["libusb"] = true
		default:
			return nil, fmt.Errorf("Unknown package %q – available: smartmontools, libusb, all", p) //nolint:staticcheck // ST1005: printed to the user as a sentence
		}
	}
	if len(wanted) == 0 {
		for _, o := range OptionalPackages {
			wanted[o.Name] = true
		}
	}
	return wanted, nil
}

func (a *App) cmdInstall(args []string) int {
	fs := a.newFlags("install", "Usage: smartdisk install [-y] [smartmontools|libusb|all]")
	yes := fs.Bool("y", false, "do not ask for confirmation")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	wanted, err := selectPackages(pos)
	if err != nil {
		a.errorln(err)
		return 2
	}
	if a.linux() {
		return a.linuxPackages()
	}

	brew := a.Sys.Brew()
	if brew == "" {
		a.errorln(a.paint(term.Yellow, "Homebrew was not found."))
		a.errorln("Install it from https://brew.sh, then run `smartdisk install` again:")
		a.errorln(`  /bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"`)
		return 1
	}

	p := a.out()
	p.Header("Optional components")
	var todo []string
	for _, o := range OptionalPackages {
		if !wanted[o.Name] {
			continue
		}
		if v, ok := a.brewInstalled(brew, o.Name); ok {
			p.Row(o.Name, a.paint(term.Green, "● installed")+"  "+a.paint(term.Dim, v))
		} else {
			p.Row(o.Name, a.paint(term.Yellow, "○ missing")+"  "+a.paint(term.Dim, o.Purpose))
			todo = append(todo, o.Name)
		}
	}
	a.println()
	if len(todo) == 0 {
		a.println("Everything is installed.")
		return 0
	}
	if !*yes && a.Interactive {
		if !a.ask(fmt.Sprintf("Install %s with Homebrew? [Y/n] ", strings.Join(todo, " and ")), true) {
			a.println("Nothing installed.")
			return 0
		}
	}
	name, cmdArgs, err := a.brewArgs(brew, append([]string{"install"}, todo...)...)
	if err != nil {
		return a.fail(err)
	}
	a.println(a.paint(term.Dim, "$ "+strings.Join(append([]string{name}, cmdArgs...), " ")))
	if err := a.Run(name, cmdArgs...); err != nil {
		a.errorln(a.paint(term.Red, "Installation failed: "+err.Error()))
		return 1
	}
	a.println()
	a.println(a.paint(term.Green, "Done.") + " Check the result with: smartdisk --info")
	return 0
}

// linuxPackages names the distribution packages smartdisk can use; they
// come from the system's package manager, not from smartdisk.
func (a *App) linuxPackages() int {
	p := a.out()
	p.Header("Optional components")
	p.Row("smartmontools", a.paint(term.Dim, "drive database (model-specific attribute formats) and smartctl fallback"))
	p.Row("exfatprogs", a.paint(term.Dim, "formatting as exFAT (`smartdisk format`, `wipe`)"))
	p.Row("dosfstools", a.paint(term.Dim, "formatting as FAT32"))
	a.println()
	a.println("SMART over USB needs nothing extra on Linux. Install the packages with your package manager:")
	a.println("  sudo apt install smartmontools exfatprogs dosfstools      # Debian, Ubuntu")
	a.println("  sudo dnf install smartmontools exfatprogs dosfstools      # Fedora, RHEL")
	a.println("  sudo pacman -S smartmontools exfatprogs dosfstools        # Arch")
	a.println("`smartdisk about` shows what is installed.")
	return 0
}
