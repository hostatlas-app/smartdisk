// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const profile = `mode: set
example.com/m/internal/a/a.go:1.1,2.2 3 1
example.com/m/internal/a/a.go:3.1,4.2 1 0
example.com/m/internal/a/a.go:3.1,4.2 1 1
example.com/m/internal/b/b_darwin.go:1.1,2.2 10 0
example.com/m/internal/b/b.go:1.1,2.2 4 0
example.com/m/main.go:1.1,2.2 50 0
`

func TestParse(t *testing.T) {
	c, err := Parse(strings.NewReader(profile), "example.com/m", "internal/", regexp.MustCompile(`_darwin\.go$`))
	if err != nil {
		t.Fatal(err)
	}
	// a.go: 4 statements, all covered (the duplicate block was covered by one run); b.go: 4 uncovered.
	if c.Total != 8 || c.Covered != 4 || c.Percent() != 50 {
		t.Errorf("%+v %.1f", c, c.Percent())
	}
	if c.ByPackage["internal/a"] != [2]int{4, 4} || c.ByPackage["internal/b"] != [2]int{0, 4} {
		t.Errorf("packages %v", c.ByPackage)
	}
	all, _ := Parse(strings.NewReader(profile), "example.com/m", "", nil)
	if all.Total != 68 {
		t.Errorf("total %d", all.Total)
	}
	if (Coverage{}).Percent() != 100 {
		t.Error("empty coverage")
	}
}

func TestParseErrors(t *testing.T) {
	for _, in := range []string{"", "nope", "mode: set\nx.go:1.1,2.2 a 1", "mode: set\ntoo few"} {
		if _, err := Parse(strings.NewReader(in), "m", "", nil); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestRun(t *testing.T) {
	dir := t.TempDir()
	wd, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(wd) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile("go.mod", []byte("module example.com/m\n\ngo 1.27\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "c.out"), []byte(profile), 0o600)
	var out bytes.Buffer
	if err := run([]string{"-profile", "c.out", "-prefix", "internal/", "-exclude", `_darwin\.go$`, "-min", "50"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), " 50.0%  total (minimum 50.0%)") || !strings.Contains(out.String(), "100.0%  internal/a") {
		t.Errorf("output:\n%s", out.String())
	}
	if err := run([]string{"-profile", "c.out", "-prefix", "internal/", "-min", "51"}, &out); err == nil || !strings.Contains(err.Error(), "below the minimum") {
		t.Errorf("err = %v", err)
	}
	for _, args := range [][]string{{"-exclude", "("}, {"-profile", "missing.out"}, {"-bogus"}} {
		if err := run(args, &out); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	_ = os.Remove("go.mod")
	if err := run([]string{"-profile", "c.out"}, &out); err == nil {
		t.Error("missing go.mod accepted")
	}
	_ = os.WriteFile("go.mod", []byte("go 1.27\n"), 0o600)
	if err := run([]string{"-profile", "c.out"}, &out); err == nil {
		t.Error("go.mod without module accepted")
	}
}
