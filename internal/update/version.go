// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"strconv"
	"strings"
)

// Version is a parsed vMAJOR.MINOR.PATCH[-PRERELEASE] version.
type Version struct {
	Major, Minor, Patch int
	Pre                 string // "" for a release
}

// Parse parses a version with or without the leading "v". It rejects
// anything else (e.g. "dev" or build metadata).
func Parse(v string) (Version, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	var out Version
	if i := strings.IndexByte(v, '-'); i >= 0 {
		v, out.Pre = v[:i], v[i+1:]
		if out.Pre == "" {
			return Version{}, false
		}
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return Version{}, false
	}
	nums := []*int{&out.Major, &out.Minor, &out.Patch}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 || (len(p) > 1 && p[0] == '0') {
			return Version{}, false
		}
		*nums[i] = n
	}
	return out, true
}

// IsRelease reports whether v is a parseable version (not "dev").
func IsRelease(v string) bool {
	_, ok := Parse(v)
	return ok
}

// Compare returns -1, 0 or 1 following semantic versioning: a pre-release
// sorts before its release, and pre-release identifiers compare numerically
// when both are numbers (rc2 < rc10). Unparseable versions sort lowest.
func Compare(a, b string) int {
	va, okA := Parse(a)
	vb, okB := Parse(b)
	switch {
	case !okA && !okB:
		return 0
	case !okA:
		return -1
	case !okB:
		return 1
	}
	for _, d := range [][2]int{{va.Major, vb.Major}, {va.Minor, vb.Minor}, {va.Patch, vb.Patch}} {
		if d[0] != d[1] {
			return sign(d[0] - d[1])
		}
	}
	switch {
	case va.Pre == vb.Pre:
		return 0
	case va.Pre == "":
		return 1
	case vb.Pre == "":
		return -1
	}
	return comparePre(va.Pre, vb.Pre)
}

func comparePre(a, b string) int {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		if c := compareIdent(pa[i], pb[i]); c != 0 {
			return c
		}
	}
	return sign(len(pa) - len(pb))
}

// compareIdent compares one pre-release identifier. Numeric identifiers
// compare numerically and sort before alphanumeric ones (SemVer 2.0 §11);
// identifiers like "rc10" are split into prefix and number for the expected
// rc2 < rc10 ordering.
func compareIdent(a, b string) int {
	na, errA := strconv.Atoi(a)
	nb, errB := strconv.Atoi(b)
	switch {
	case errA == nil && errB == nil:
		return sign(na - nb)
	case errA == nil:
		return -1
	case errB == nil:
		return 1
	}
	pa, numA := splitTrailingNumber(a)
	pb, numB := splitTrailingNumber(b)
	if pa == pb && numA >= 0 && numB >= 0 {
		return sign(numA - numB)
	}
	return strings.Compare(a, b)
}

func splitTrailingNumber(s string) (string, int) {
	i := len(s)
	for i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
		i--
	}
	if i == len(s) {
		return s, -1
	}
	n, err := strconv.Atoi(s[i:])
	if err != nil {
		return s, -1
	}
	return s[:i], n
}

func sign(n int) int {
	switch {
	case n < 0:
		return -1
	case n > 0:
		return 1
	}
	return 0
}
