// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

var errQuit = errors.New("cancelled")

func interactive() bool { return isTerminal(os.Stdin) && isTerminal(os.Stdout) }

// pickDisks lists all physical disks and asks the user to choose.
// With allowAll, an empty answer selects every disk; several numbers may be
// given separated by spaces or commas. Disk IDs (disk4) are accepted too.
func pickDisks(allowAll bool) ([]*Disk, error) {
	disks, err := listDisks()
	if err != nil {
		return nil, err
	}
	if len(disks) == 0 {
		return nil, errors.New("no physical disks found")
	}
	fmt.Println()
	printList(disks, true)
	fmt.Println()

	prompt := fmt.Sprintf("Choose a disk [1-%d]", len(disks))
	if allowAll {
		prompt += ", several separated by spaces, Enter = all"
	}
	prompt += ", q = quit: "

	in := bufio.NewReader(os.Stdin)
	for {
		fmt.Print(col(cBold, prompt))
		line, err := in.ReadString('\n')
		if err != nil && line == "" {
			fmt.Println()
			return nil, errQuit
		}
		line = strings.TrimSpace(line)
		switch {
		case line == "q" || line == "Q":
			return nil, errQuit
		case line == "" && allowAll:
			fmt.Println()
			return disks, nil
		case line == "":
			continue
		}
		chosen, perr := parseChoice(line, disks)
		if perr != nil {
			fmt.Println(col(cYellow, "  "+perr.Error()))
			continue
		}
		if !allowAll && len(chosen) > 1 {
			fmt.Println(col(cYellow, "  Please choose a single disk."))
			continue
		}
		fmt.Println()
		return chosen, nil
	}
}

func parseChoice(line string, disks []*Disk) ([]*Disk, error) {
	var out []*Disk
	seen := map[string]bool{}
	for _, tok := range strings.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == ',' || r == ';' }) {
		var d *Disk
		if n, err := strconv.Atoi(tok); err == nil {
			if n < 1 || n > len(disks) {
				return nil, fmt.Errorf("there is no %d – please enter 1 to %d", n, len(disks))
			}
			d = disks[n-1]
		} else {
			id, err := normalizeDiskID(tok)
			if err != nil {
				return nil, fmt.Errorf("%q is not valid – please enter a number from the list", tok)
			}
			for _, x := range disks {
				if x.ID == id || strings.HasPrefix(id, x.ID+"s") {
					d = x
				}
			}
			if d == nil {
				return nil, fmt.Errorf("%s is not in the list", id)
			}
		}
		if !seen[d.ID] {
			seen[d.ID] = true
			out = append(out, d)
		}
	}
	return out, nil
}
