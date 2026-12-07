// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package macos

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestCreateScratch(t *testing.T) {
	dir := t.TempDir()
	f, err := (&System{}).CreateScratch(dir)
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, ".smartdisk-bench-*"))
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	data := bytes.Repeat([]byte{0x5A}, 1<<20)
	if _, err := f.WriteAt(data, 1<<20); err != nil {
		t.Fatal(err)
	}
	back := make([]byte, len(data))
	if _, err := f.ReadAt(back, 1<<20); err != nil || !bytes.Equal(back, data) {
		t.Fatalf("read back: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(files[0]); !os.IsNotExist(err) {
		t.Errorf("test file left behind: %v", err)
	}
	if _, err := (&System{}).CreateScratch(filepath.Join(dir, "missing")); err == nil {
		t.Error("created in a missing folder")
	}
}
