// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// optionalPackages are the Homebrew formulae smartdisk can make use of.
var optionalPackages = []struct{ name, purpose string }{
	{"smartmontools", "drive database (model-specific attribute formats) and smartctl fallback"},
	{"libusb", "SMART over USB (`smartdisk usb`)"},
}

// brewCommand builds a brew invocation. Homebrew refuses to run as root, so
// under sudo it is run as the invoking user.
func brewCommand(brew string, args ...string) (*exec.Cmd, error) {
	if os.Geteuid() != 0 {
		return exec.Command(brew, args...), nil
	}
	user := os.Getenv("SUDO_USER")
	if user == "" || user == "root" {
		return nil, fmt.Errorf("Homebrew cannot run as root – please run `smartdisk install` without sudo")
	}
	return exec.Command("sudo", append([]string{"-u", user, "-H", brew}, args...)...), nil
}

func brewInstalled(brew, pkg string) (string, bool) {
	cmd, err := brewCommand(brew, "list", "--versions", pkg)
	if err != nil {
		return "", false
	}
	b, err := cmd.Output()
	v := strings.TrimSpace(string(b))
	return strings.TrimPrefix(v, pkg+" "), err == nil && v != ""
}

func cmdInstall(args []string) int {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	yes := fs.Bool("y", false, "do not ask for confirmation")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: smartdisk install [-y] [smartmontools|libusb|all]")
		fs.PrintDefaults()
	}
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}

	wanted := map[string]bool{}
	for _, p := range pos {
		switch p {
		case "all":
			for _, o := range optionalPackages {
				wanted[o.name] = true
			}
		case "smartmontools", "smartctl":
			wanted["smartmontools"] = true
		case "libusb":
			wanted["libusb"] = true
		default:
			fmt.Fprintf(os.Stderr, "Unknown package %q – available: smartmontools, libusb, all\n", p)
			return 2
		}
	}
	if len(wanted) == 0 {
		for _, o := range optionalPackages {
			wanted[o.name] = true
		}
	}

	brew := findBrew()
	if brew == "" {
		fmt.Fprintln(os.Stderr, col(cYellow, "Homebrew was not found."))
		fmt.Fprintln(os.Stderr, "Install it from https://brew.sh, then run `smartdisk install` again:")
		fmt.Fprintln(os.Stderr, `  /bin/bash -c "$(curl -fsSL https://raw.githubusercontent.com/Homebrew/install/HEAD/install.sh)"`)
		return 1
	}

	header("Optional components")
	var todo []string
	for _, o := range optionalPackages {
		if !wanted[o.name] {
			continue
		}
		if v, ok := brewInstalled(brew, o.name); ok {
			row(o.name, col(cGreen, "● installed")+"  "+col(cDim, v))
		} else {
			row(o.name, col(cYellow, "○ missing")+"  "+col(cDim, o.purpose))
			todo = append(todo, o.name)
		}
	}
	fmt.Println()
	if len(todo) == 0 {
		fmt.Println("Everything is installed.")
		return 0
	}

	if !*yes && interactive() {
		fmt.Printf("Install %s with Homebrew? [Y/n] ", strings.Join(todo, " and "))
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a == "n" || a == "no" {
			fmt.Println("Nothing installed.")
			return 0
		}
	}

	cmd, err := brewCommand(brew, append([]string{"install"}, todo...)...)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	fmt.Println(col(cDim, "$ "+strings.Join(cmd.Args, " ")))
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, col(cRed, "Installation failed: "+err.Error()))
		return 1
	}
	fmt.Println()
	fmt.Println(col(cGreen, "Done.") + " Check the result with: smartdisk --info")
	return 0
}
