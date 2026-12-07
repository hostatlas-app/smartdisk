// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package driveid computes the stable drive ID of the HostAtlas SmartDisk Cloud
// (HD-XXXXX-XXXXX) from a drive's model and serial number.
//
// The algorithm must match driveIdFor in the cloud Worker exactly; both
// sides are tested against the shared vectors in testdata/vectors.json.
// That file is the source of truth. A copy lives in hostatlas-app/smartdisk-cloud
// at test/fixtures/drive-id-vectors.json; both must stay in sync.
package driveid

import (
	"crypto/sha256"
	"strings"
)

// Context separates drive IDs from other hashes of the same input.
const Context = "smartdisk-drive-v1"

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NormalizeKey trims, collapses whitespace and upper-cases a model or serial
// number. The server additionally applies Unicode NFKC, a no-op for ASCII.
func NormalizeKey(s string) string { return strings.ToUpper(strings.Join(strings.Fields(s), " ")) }

// ID returns the drive ID, or "" when model or serial is empty or contains
// non-ASCII characters (there only the server's NFKC-based value is
// authoritative).
func ID(model, serial string) string {
	m, s := NormalizeKey(model), NormalizeKey(serial)
	if m == "" || s == "" {
		return ""
	}
	for _, r := range m + s {
		if r > 0x7e {
			return ""
		}
	}
	sum := sha256.Sum256([]byte(Context + "\x00" + m + "\x00" + s))
	var b strings.Builder
	b.WriteString("HD-")
	for i := 0; i < 10; i++ {
		if i == 5 {
			b.WriteByte('-')
		}
		b.WriteByte(crockford[sum[i]&31])
	}
	return b.String()
}
