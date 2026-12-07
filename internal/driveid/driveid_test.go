// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package driveid

import (
	"encoding/json"
	"os"
	"testing"
)

// The vectors are shared with the cloud Worker's tests (a copy lives in
// hostatlas-app/smartdisk-cloud at test/fixtures/drive-id-vectors.json, keep
// both in sync), so both implementations are pinned to the same results.
func TestVectors(t *testing.T) {
	b, err := os.ReadFile("testdata/vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		Vectors []struct{ Model, Serial, ID string }
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Vectors) < 4 {
		t.Fatal("too few vectors")
	}
	for _, v := range f.Vectors {
		if got := ID(v.Model, v.Serial); got != v.ID {
			t.Errorf("ID(%q, %q) = %s, want %s", v.Model, v.Serial, got, v.ID)
		}
	}
}

func TestEdgeCases(t *testing.T) {
	if ID("", "x") != "" || ID("x", "  ") != "" {
		t.Error("empty model or serial must give no ID")
	}
	if ID("Modell ä", "1") != "" {
		t.Error("non-ASCII input must give no local ID")
	}
	if NormalizeKey("  a \t b\n") != "A B" {
		t.Error("NormalizeKey")
	}
	id := ID("A", "B")
	if len(id) != len("HD-XXXXX-XXXXX") || id[:3] != "HD-" || id[8] != '-' {
		t.Errorf("format %q", id)
	}
}
