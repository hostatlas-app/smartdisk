// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// covergate fails CI when statement coverage drops below a minimum.
//
//	go test -coverprofile=cover.out ./...
//	go run ./tools/covergate -profile cover.out -min 95 -prefix internal/ -exclude '_darwin\.go$'
//
// Only files under -prefix count; -exclude drops files that can only be
// exercised on real hardware (the thin cgo layers, see TESTING.md).
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Coverage is the statement coverage of a set of files.
type Coverage struct {
	Total, Covered int
	ByPackage      map[string][2]int // package dir → covered, total
}

// Percent is the covered share in percent (100 for no statements).
func (c Coverage) Percent() float64 {
	if c.Total == 0 {
		return 100
	}
	return float64(c.Covered) * 100 / float64(c.Total)
}

// Parse reads a Go cover profile. Blocks listed more than once (one entry
// per test binary) count as covered when any run covered them.
func Parse(r io.Reader, module, prefix string, exclude *regexp.Regexp) (Coverage, error) {
	type block struct {
		stmts   int
		covered bool
	}
	blocks := map[string]*block{}
	sc := bufio.NewScanner(r)
	first := true
	for sc.Scan() {
		line := sc.Text()
		if first {
			first = false
			if !strings.HasPrefix(line, "mode: ") {
				return Coverage{}, errors.New("not a cover profile")
			}
			continue
		}
		if line == "" {
			continue
		}
		// file.go:l.c,l.c stmts count
		f := strings.Fields(line)
		if len(f) != 3 {
			return Coverage{}, fmt.Errorf("bad line %q", line)
		}
		stmts, err1 := strconv.Atoi(f[1])
		count, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil {
			return Coverage{}, fmt.Errorf("bad line %q", line)
		}
		file := strings.TrimPrefix(f[0][:strings.LastIndexByte(f[0], ':')], module+"/")
		if !strings.HasPrefix(file, prefix) || (exclude != nil && exclude.MatchString(file)) {
			continue
		}
		b := blocks[f[0]]
		if b == nil {
			b = &block{stmts: stmts}
			blocks[f[0]] = b
		}
		b.covered = b.covered || count > 0
	}
	if err := sc.Err(); err != nil {
		return Coverage{}, err
	}
	if first {
		return Coverage{}, errors.New("empty cover profile")
	}
	c := Coverage{ByPackage: map[string][2]int{}}
	for key, b := range blocks {
		file := strings.TrimPrefix(key[:strings.LastIndexByte(key, ':')], module+"/")
		pkg := file[:max(strings.LastIndexByte(file, '/'), 0)]
		p := c.ByPackage[pkg]
		p[1] += b.stmts
		c.Total += b.stmts
		if b.covered {
			p[0] += b.stmts
			c.Covered += b.stmts
		}
		c.ByPackage[pkg] = p
	}
	return c, nil
}

func modulePath() (string, error) {
	b, err := os.ReadFile("go.mod")
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if m, ok := strings.CutPrefix(strings.TrimSpace(l), "module "); ok {
			return strings.TrimSpace(m), nil
		}
	}
	return "", errors.New("go.mod has no module line")
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("covergate", flag.ContinueOnError)
	fs.SetOutput(out)
	profile := fs.String("profile", "cover.out", "cover profile")
	minPct := fs.Float64("min", 0, "minimum total coverage in percent")
	prefix := fs.String("prefix", "", "only count files under this path")
	excl := fs.String("exclude", "", "regexp of files to leave out")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var exclude *regexp.Regexp
	if *excl != "" {
		var err error
		if exclude, err = regexp.Compile(*excl); err != nil {
			return err
		}
	}
	module, err := modulePath()
	if err != nil {
		return err
	}
	f, err := os.Open(*profile)
	if err != nil {
		return err
	}
	defer f.Close()
	c, err := Parse(f, module, *prefix, exclude)
	if err != nil {
		return err
	}
	pkgs := make([]string, 0, len(c.ByPackage))
	for p := range c.ByPackage {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	for _, p := range pkgs {
		v := c.ByPackage[p]
		fmt.Fprintf(out, "%6.1f%%  %s\n", Coverage{Covered: v[0], Total: v[1]}.Percent(), p)
	}
	fmt.Fprintf(out, "%6.1f%%  total (minimum %.1f%%)\n", c.Percent(), *minPct)
	if c.Percent() < *minPct {
		return fmt.Errorf("coverage %.1f%% is below the minimum of %.1f%%", c.Percent(), *minPct)
	}
	return nil
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "covergate:", err)
		os.Exit(1)
	}
}
