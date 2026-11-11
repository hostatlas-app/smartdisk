// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCompareVersions(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"v0.4.0", "v0.4.0", 0},
		{"v0.5.0", "v0.4.9", 1},
		{"v0.4.10", "v0.4.9", 1},
		{"v1.0.0", "v0.99.99", 1},
		{"v0.5.0-rc1", "v0.5.0", -1},
		{"v0.5.0", "v0.5.0-rc1", 1},
		{"v0.5.0-rc2", "v0.5.0-rc1", 1},
		{"0.4.0", "v0.4.0", 0},
	} {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compare(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
	if _, _, ok := semver("dev"); ok {
		t.Error("dev must not parse as a release version")
	}
}

func TestEmbeddedReleaseKey(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(releasePublicKey))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		t.Fatal("release/release.pub must be embedded as a valid Ed25519 public key")
	}
}

// fakeRelease serves version.json, checksums.txt, its signature and a binary.
type fakeRelease struct {
	bin, checksums, sig []byte
}

func newFakeRelease(t *testing.T, priv ed25519.PrivateKey, bin []byte) (*httptest.Server, *fakeRelease) {
	t.Helper()
	name := "smartdisk-" + runtime.GOOS + "-" + runtime.GOARCH
	sum := sha256.Sum256(bin)
	fr := &fakeRelease{bin: bin, checksums: []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), name))}
	fr.sig = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, fr.checksums)) + "\n")
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version.json":
			json.NewEncoder(w).Encode(map[string]any{
				"name": "smartdisk", "version": "v9.9.9", "released_at": "2026-11-11T00:00:00Z",
				"platforms": map[string]string{runtime.GOOS + "/" + runtime.GOARCH: srv.URL + "/v9.9.9/" + name},
				"checksums": srv.URL + "/v9.9.9/checksums.txt", "signature": srv.URL + "/v9.9.9/checksums.txt.sig",
			})
		case "/v9.9.9/" + name:
			w.Write(fr.bin)
		case "/v9.9.9/checksums.txt":
			w.Write(fr.checksums)
		case "/v9.9.9/checksums.txt.sig":
			w.Write(fr.sig)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, fr
}

func TestDownloadVerified(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	srv, fr := newFakeRelease(t, priv, []byte("new smartdisk binary"))

	m, err := fetchManifest(srv.URL)
	if err != nil || m.Version != "v9.9.9" {
		t.Fatalf("manifest: %v %+v", err, m)
	}
	bin, err := downloadVerified(m, pubB64)
	if err != nil || string(bin) != "new smartdisk binary" {
		t.Fatalf("valid release rejected: %v", err)
	}

	// Binary swapped, checksums.txt untouched → checksum mismatch.
	fr.bin = []byte("evil binary")
	if _, err := downloadVerified(m, pubB64); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Errorf("tampered binary accepted: %v", err)
	}

	// Binary *and* checksums.txt replaced by an attacker → signature check fails.
	sum := sha256.Sum256(fr.bin)
	fr.checksums = []byte(hex.EncodeToString(sum[:]) + "  smartdisk-" + runtime.GOOS + "-" + runtime.GOARCH + "\n")
	if _, err := downloadVerified(m, pubB64); err == nil || !strings.Contains(err.Error(), "INVALID") {
		t.Errorf("forged checksums accepted: %v", err)
	}

	// Signed with a different key → rejected.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	fr.sig = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(other, fr.checksums)))
	if _, err := downloadVerified(m, pubB64); err == nil {
		t.Error("signature from a foreign key accepted")
	}
}

func TestReplaceExecutable(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "smartdisk")
	if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := replaceExecutable(target, []byte("new")); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(target)
	fi, _ := os.Stat(target)
	if string(b) != "new" || fi.Mode().Perm() != 0o755 {
		t.Errorf("got %q %v", b, fi.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".smartdisk-update-*")); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
}
