// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCompare(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"v0.4.1", "v0.4.0", 1},
		{"v0.4.0", "v0.4.1", -1},
		{"v0.4.0", "0.4.0", 0},
		{"v1.0.0", "v0.99.99", 1},
		{"v0.10.0", "v0.9.0", 1},
		{"v1.0.0-rc1", "v1.0.0", -1},
		{"v1.0.0", "v1.0.0-rc1", 1},
		{"v1.0.0-rc2", "v1.0.0-rc10", -1},
		{"v1.0.0-alpha", "v1.0.0-beta", -1},
		{"v1.0.0-1", "v1.0.0-alpha", -1},
		{"v1.0.0-alpha", "v1.0.0-1", 1},
		{"v1.0.0-2", "v1.0.0-10", -1},
		{"v1.0.0-alpha", "v1.0.0-alpha.1", -1},
		{"v1.0.0-rc.1", "v1.0.0-rc.1", 0},
		{"dev", "v0.0.1", -1},
		{"v0.0.1", "dev", 1},
		{"dev", "garbage", 0},
	}
	for _, c := range cases {
		if got := Compare(c.a, c.b); got != c.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestParse(t *testing.T) {
	good := map[string]Version{
		"v1.2.3":       {1, 2, 3, ""},
		"1.2.3":        {1, 2, 3, ""},
		" v0.0.0 ":     {0, 0, 0, ""}, //nolint:gocritic // mapKey: the spaces are the test (input is trimmed)
		"v1.2.3-rc.1":  {1, 2, 3, "rc.1"},
		"v10.20.30-a1": {10, 20, 30, "a1"},
	}
	for in, want := range good {
		got, ok := Parse(in)
		if !ok || got != want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"", "dev", "v1", "v1.2", "v1.2.3.4", "v1.2.x", "v1.-2.3", "v01.2.3", "v1.2.3-", "vv1.2.3", "v1.2.3+build"} {
		if _, ok := Parse(in); ok {
			t.Errorf("Parse(%q) accepted", in)
		}
	}
	if IsRelease("dev") || !IsRelease("v0.4.1") {
		t.Error("IsRelease")
	}
}

func TestSplitTrailingNumber(t *testing.T) {
	if p, n := splitTrailingNumber("rc12"); p != "rc" || n != 12 {
		t.Errorf("got %q %d", p, n)
	}
	if p, n := splitTrailingNumber("beta"); p != "beta" || n != -1 {
		t.Errorf("got %q %d", p, n)
	}
	// Overflowing numbers are treated as text.
	if _, n := splitTrailingNumber("x99999999999999999999999"); n != -1 {
		t.Errorf("overflow gave %d", n)
	}
}

func TestEmbeddedKey(t *testing.T) {
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(PublicKey))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		t.Fatalf("embedded release key is not a base64 Ed25519 key (%d bytes, %v)", len(pub), err)
	}
}

func TestNewDefaults(t *testing.T) {
	up := New("", "ua", "darwin/arm64")
	if up.BaseURL != DefaultURL || up.PublicKey != PublicKey || up.HTTP.CheckRedirect == nil || up.RunVersion == nil {
		t.Errorf("defaults: %+v", up)
	}
	if up := New("https://example.test/", "", ""); up.BaseURL != "https://example.test" {
		t.Errorf("trailing slash not trimmed: %q", up.BaseURL)
	}
}

// fakeRelease serves a release bucket signed with a test key.
type fakeRelease struct {
	srv       *httptest.Server
	priv      ed25519.PrivateKey
	pub       string
	version   string
	bin       []byte
	manifest  map[string]any // overrides of version.json fields
	checksums []byte         // nil: computed from bin
	sig       []byte         // nil: signature of checksums
	hits      map[string]int
	extra     map[string]http.HandlerFunc
}

const testPlatform = "darwin/arm64"

func newFakeRelease(t *testing.T) *fakeRelease {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeRelease{
		priv: priv, pub: base64.StdEncoding.EncodeToString(pub),
		version: "v9.9.9", bin: []byte("#!fake smartdisk binary\n"),
		manifest: map[string]any{}, hits: map[string]int{}, extra: map[string]http.HandlerFunc{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRelease) binName() string { return "smartdisk_darwin_arm64" }

func (f *fakeRelease) checksumFile() []byte {
	if f.checksums != nil {
		return f.checksums
	}
	sum := sha256.Sum256(f.bin)
	return []byte(hex.EncodeToString(sum[:]) + "  " + f.binName() + "\n" +
		strings.Repeat("0", 64) + "  smartdisk_linux_amd64\n")
}

func (f *fakeRelease) serve(w http.ResponseWriter, r *http.Request) {
	f.hits[r.URL.Path]++
	if h, ok := f.extra[r.URL.Path]; ok {
		h(w, r)
		return
	}
	dir := "/" + f.version + "/"
	switch r.URL.Path {
	case "/version.json":
		m := map[string]any{
			"name": "smartdisk", "version": f.version, "released_at": "2026-11-11T10:00:00Z",
			"platforms": map[string]string{testPlatform: f.srv.URL + dir + f.binName()},
			"checksums": f.srv.URL + dir + "checksums.txt",
			"signature": f.srv.URL + dir + "checksums.txt.sig",
		}
		for k, v := range f.manifest {
			m[k] = v
		}
		_ = json.NewEncoder(w).Encode(m)
	case dir + "checksums.txt":
		_, _ = w.Write(f.checksumFile())
	case dir + "checksums.txt.sig":
		sig := f.sig
		if sig == nil {
			sig = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(f.priv, f.checksumFile())) + "\n")
		}
		_, _ = w.Write(sig)
	case dir + f.binName():
		_, _ = w.Write(f.bin)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeRelease) updater() *Updater {
	up := New(f.srv.URL, "smartdisk-test", testPlatform)
	up.PublicKey = f.pub
	up.RunVersion = func(_ context.Context, path string) (string, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", err
		}
		if string(b) != string(f.bin) {
			return "", errors.New("unexpected binary")
		}
		return "smartdisk " + f.version + "\nCopyright …\n", nil
	}
	return up
}

func TestUpdateHappyPath(t *testing.T) {
	f := newFakeRelease(t)
	up := f.updater()
	ctx := context.Background()
	m, err := up.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != "v9.9.9" || m.ReleasedAt.IsZero() {
		t.Errorf("manifest %+v", m)
	}
	bin, err := up.Download(ctx, m)
	if err != nil {
		t.Fatal(err)
	}
	if string(bin) != string(f.bin) {
		t.Error("binary differs")
	}
	if err := up.CheckVersion(ctx, bin, m.Version); err != nil {
		t.Fatal(err)
	}
}

func TestLatestRejects(t *testing.T) {
	cases := map[string]map[string]any{
		"wrong name":         {"name": "xport"},
		"empty version":      {"version": ""},
		"no v prefix":        {"version": "9.9.9"},
		"unparsable version": {"version": "vlatest"},
	}
	for name, override := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFakeRelease(t)
			f.manifest = override
			if _, err := f.updater().Latest(context.Background()); err == nil {
				t.Error("accepted")
			}
		})
	}
	t.Run("not json", func(t *testing.T) {
		f := newFakeRelease(t)
		f.extra["/version.json"] = func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) }
		if _, err := f.updater().Latest(context.Background()); err == nil || !strings.Contains(err.Error(), "version.json") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("http error", func(t *testing.T) {
		f := newFakeRelease(t)
		f.extra["/version.json"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }
		if _, err := f.updater().Latest(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("too large", func(t *testing.T) {
		f := newFakeRelease(t)
		f.extra["/version.json"] = func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat(" ", 64<<10+1)))
		}
		if _, err := f.updater().Latest(context.Background()); err == nil || !strings.Contains(err.Error(), "too large") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("plain http to a remote host", func(t *testing.T) {
		up := New("http://releases.example.com", "", testPlatform)
		if _, err := up.Latest(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTPS") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		f := newFakeRelease(t)
		up := f.updater()
		f.srv.Close()
		if _, err := up.Latest(context.Background()); err == nil {
			t.Error("accepted")
		}
	})
}

func TestDownloadRejects(t *testing.T) {
	ctx := context.Background()
	run := func(t *testing.T, f *fakeRelease, wantErr string) {
		t.Helper()
		up := f.updater()
		m, err := up.Latest(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := up.Download(ctx, m); err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("err = %v, want %q", err, wantErr)
		}
	}
	t.Run("tampered binary", func(t *testing.T) {
		f := newFakeRelease(t)
		f.checksums = f.checksumFile()
		f.bin = []byte("evil")
		run(t, f, "checksum mismatch")
	})
	t.Run("bad signature", func(t *testing.T) {
		f := newFakeRelease(t)
		_, other, _ := ed25519.GenerateKey(rand.Reader)
		f.sig = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(other, f.checksumFile())))
		run(t, f, "INVALID")
	})
	t.Run("signature not base64", func(t *testing.T) {
		f := newFakeRelease(t)
		f.sig = []byte("!!!")
		run(t, f, "INVALID")
	})
	t.Run("binary not listed", func(t *testing.T) {
		f := newFakeRelease(t)
		f.checksums = []byte(strings.Repeat("a", 64) + "  other\n")
		run(t, f, "not listed")
	})
	t.Run("no binary for platform", func(t *testing.T) {
		f := newFakeRelease(t)
		f.manifest["platforms"] = map[string]string{"linux/amd64": "x"}
		run(t, f, "no binary for darwin/arm64")
	})
	t.Run("binary on a foreign host", func(t *testing.T) {
		f := newFakeRelease(t)
		f.manifest["platforms"] = map[string]string{testPlatform: "https://evil.example/v9.9.9/smartdisk_darwin_arm64"}
		run(t, f, "refusing")
	})
	t.Run("checksums from another version", func(t *testing.T) {
		f := newFakeRelease(t)
		f.manifest["checksums"] = f.srv.URL + "/v0.1.0/checksums.txt"
		run(t, f, "outside")
	})
	t.Run("signature missing", func(t *testing.T) {
		f := newFakeRelease(t)
		f.extra["/v9.9.9/checksums.txt.sig"] = http.NotFound
		run(t, f, "HTTP 404")
	})
	t.Run("checksums missing", func(t *testing.T) {
		f := newFakeRelease(t)
		f.extra["/v9.9.9/checksums.txt"] = http.NotFound
		run(t, f, "HTTP 404")
	})
	t.Run("binary missing", func(t *testing.T) {
		f := newFakeRelease(t)
		f.extra["/v9.9.9/smartdisk_darwin_arm64"] = http.NotFound
		run(t, f, "HTTP 404")
	})
	t.Run("invalid embedded key", func(t *testing.T) {
		f := newFakeRelease(t)
		f.pub = "short"
		run(t, f, "release key is invalid")
	})
}

func TestRedirects(t *testing.T) {
	ctx := context.Background()
	t.Run("same host is followed", func(t *testing.T) {
		f := newFakeRelease(t)
		f.extra["/v9.9.9/checksums.txt.sig"] = func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/v9.9.9/real.sig", http.StatusFound)
		}
		f.extra["/v9.9.9/real.sig"] = func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(f.priv, f.checksumFile()))))
		}
		up := f.updater()
		m, err := up.Latest(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := up.Download(ctx, m); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("foreign host is refused", func(t *testing.T) {
		evil := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			t.Error("request reached the foreign server")
		}))
		defer evil.Close()
		f := newFakeRelease(t)
		f.extra["/version.json"] = func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, evil.URL+"/version.json", http.StatusFound)
		}
		if _, err := f.updater().Latest(ctx); err == nil || !strings.Contains(err.Error(), "refusing redirect") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("loop is stopped", func(t *testing.T) {
		f := newFakeRelease(t)
		f.extra["/version.json"] = func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/version.json", http.StatusFound)
		}
		if _, err := f.updater().Latest(ctx); err == nil || !strings.Contains(err.Error(), "too many redirects") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestCheckAssetURL(t *testing.T) {
	base := "https://releases.smartdisk.io"
	ok := []string{
		base + "/v1.2.3/smartdisk_darwin_arm64",
		base + "/v1.2.3/checksums.txt",
	}
	for _, u := range ok {
		if err := checkAssetURL(base, "v1.2.3", u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	bad := []string{
		"http://releases.smartdisk.io/v1.2.3/checksums.txt", // scheme downgrade
		"https://evil.example/v1.2.3/checksums.txt",         // other host
		"https://releases.smartdisk.io:8443/v1.2.3/x",       // other port
		base + "/v1.2.2/checksums.txt",                      // other version
		base + "/latest/checksums.txt",                      // moving folder
		base + "/v1.2.3/",                                   // no file
		base + "/v1.2.3/sub/file",                           // subdirectory
		base + "/v1.2.3/..%2Fx",                             // encoded slash decodes to /
		base + "/v1.2.3/a\\b",                               // backslash
		base + "/v1.2.3/checksums.txt?x=1",                  // query
		base + "/v1.2.3/checksums.txt#frag",                 // fragment
		base + "/v1.2.3x/checksums.txt",                     // version prefix only
		"://bad",                                            // unparseable
	}
	for _, u := range bad {
		if err := checkAssetURL(base, "v1.2.3", u); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
	// Base with a path prefix.
	if err := checkAssetURL("https://cdn.example/smartdisk/", "v1.0.0", "https://cdn.example/smartdisk/v1.0.0/x"); err != nil {
		t.Error(err)
	}
	if err := checkAssetURL("https://cdn.example/smartdisk", "v1.0.0", "https://cdn.example/v1.0.0/x"); err == nil {
		t.Error("asset outside the base path accepted")
	}
	if err := checkAssetURL("ftp://x", "v1.0.0", "ftp://x/v1.0.0/y"); err == nil {
		t.Error("non-HTTPS base accepted")
	}
}

func TestCheckOrigin(t *testing.T) {
	for _, u := range []string{"https://releases.smartdisk.io", "http://127.0.0.1:8080", "http://localhost:1", "http://[::1]:9"} {
		if _, err := checkOrigin(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{"http://releases.smartdisk.io", "http://10.0.0.1", "file:///etc", "", "https://", "%zz"} {
		if _, err := checkOrigin(u); err == nil {
			t.Errorf("%s accepted", u)
		}
	}
}

func TestChecksumFor(t *testing.T) {
	sums := []byte("ABCDEF  smartdisk_darwin_arm64\nbroken line\n123  smartdisk_darwin_arm64.tar.gz\n")
	if got, err := ChecksumFor(sums, "smartdisk_darwin_arm64"); err != nil || got != "abcdef" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := ChecksumFor(sums, "smartdisk"); err == nil {
		t.Error("prefix match accepted")
	}
}

func TestCheckVersion(t *testing.T) {
	ctx := context.Background()
	up := New("", "", testPlatform)
	reply := func(out string, err error) {
		up.RunVersion = func(context.Context, string) (string, error) { return out, err }
	}
	reply("smartdisk v1.2.3\n", nil)
	if err := up.CheckVersion(ctx, []byte("x"), "v1.2.3"); err != nil {
		t.Error(err)
	}
	for _, out := range []string{"smartdisk v1.2.2\n", "otherdisk v1.2.3", "smartdisk", "", "\nsmartdisk v1.2.3"} {
		reply(out, nil)
		if err := up.CheckVersion(ctx, []byte("x"), "v1.2.3"); err == nil || !strings.Contains(err.Error(), "refusing") {
			t.Errorf("%q: err = %v", out, err)
		}
	}
	reply("", errors.New("exec format error"))
	if err := up.CheckVersion(ctx, []byte("x"), "v1.2.3"); err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Errorf("err = %v", err)
	}
	// The binary handed to RunVersion is executable and removed afterwards.
	var seen string
	up.RunVersion = func(_ context.Context, path string) (string, error) {
		seen = path
		st, err := os.Stat(path)
		if err != nil || st.Mode().Perm()&0o100 == 0 {
			return "", fmt.Errorf("not executable: %w", err)
		}
		return "smartdisk v1.2.3", nil
	}
	if err := up.CheckVersion(ctx, []byte("x"), "v1.2.3"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(seen); !os.IsNotExist(err) {
		t.Error("temp binary not removed")
	}
}

func TestExecVersion(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fake")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho \"smartdisk v0.0.1 $1\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := execVersion(context.Background(), script)
	if err != nil || out != "smartdisk v0.0.1 --version\n" {
		t.Errorf("got %q, %v", out, err)
	}
}

func TestReplace(t *testing.T) {
	t.Run("writable directory", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "smartdisk")
		if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Replace(target, []byte("new"), nil); err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(target)
		st, _ := os.Stat(target)
		if string(b) != "new" || st.Mode().Perm() != 0o755 {
			t.Errorf("content %q mode %v", b, st.Mode())
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 1 {
			t.Errorf("leftover files: %v", entries)
		}
	})
	t.Run("read-only directory uses privileged", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root can write anywhere")
		}
		dir := t.TempDir()
		target := filepath.Join(dir, "smartdisk")
		if err := os.WriteFile(target, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		if err := Replace(target, []byte("new"), nil); err == nil || !strings.Contains(err.Error(), "not writable") {
			t.Errorf("without privileged: err = %v", err)
		}
		var staged []byte
		err := Replace(target, []byte("new"), func(tmp, tgt string) error {
			if tgt != target {
				t.Errorf("target %q", tgt)
			}
			staged, _ = os.ReadFile(tmp)
			return nil
		})
		if err != nil || string(staged) != "new" {
			t.Errorf("staged %q, err %v", staged, err)
		}
		want := errors.New("sudo failed")
		if err := Replace(target, []byte("new"), func(string, string) error { return want }); !errors.Is(err, want) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("rename onto a directory fails cleanly", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "smartdisk")
		if err := os.MkdirAll(filepath.Join(target, "child"), 0o755); err != nil {
			t.Fatal(err)
		}
		called := false
		_ = Replace(target, []byte("new"), func(string, string) error { called = true; return nil })
		if !called {
			t.Error("fallback not used after failed rename")
		}
		entries, _ := os.ReadDir(dir)
		if len(entries) != 1 {
			t.Errorf("temp file left behind: %v", entries)
		}
	})
}

func TestHint(t *testing.T) {
	now := time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()

	t.Run("checks once per period and caches", func(t *testing.T) {
		f := newFakeRelease(t)
		up := f.updater()
		path := filepath.Join(t.TempDir(), "sub", "state.json")
		if got := up.Hint(ctx, "v0.4.1", path, now, 24*time.Hour); got != "v9.9.9" {
			t.Errorf("hint %q", got)
		}
		if got := up.Hint(ctx, "v0.4.1", path, now.Add(time.Hour), 24*time.Hour); got != "v9.9.9" {
			t.Errorf("cached hint %q", got)
		}
		if n := f.hits["/version.json"]; n != 1 {
			t.Errorf("version.json fetched %d times", n)
		}
		up.Hint(ctx, "v0.4.1", path, now.Add(25*time.Hour), 24*time.Hour)
		if n := f.hits["/version.json"]; n != 2 {
			t.Errorf("version.json fetched %d times after expiry", n)
		}
		if st := LoadState(path); st.Latest != "v9.9.9" || !st.CheckedAt.Equal(now.Add(25*time.Hour)) {
			t.Errorf("state %+v", st)
		}
	})
	t.Run("up to date", func(t *testing.T) {
		f := newFakeRelease(t)
		if got := f.updater().Hint(ctx, "v9.9.9", filepath.Join(t.TempDir(), "s"), now, time.Hour); got != "" {
			t.Errorf("hint %q", got)
		}
	})
	t.Run("dev build and no cache are silent", func(t *testing.T) {
		f := newFakeRelease(t)
		up := f.updater()
		if up.Hint(ctx, "dev", filepath.Join(t.TempDir(), "s"), now, time.Hour) != "" || up.Hint(ctx, "v0.1.0", "", now, time.Hour) != "" {
			t.Error("hint given")
		}
		if len(f.hits) != 0 {
			t.Errorf("network used: %v", f.hits)
		}
	})
	t.Run("failure is cached and keeps the old answer", func(t *testing.T) {
		f := newFakeRelease(t)
		up := f.updater()
		path := filepath.Join(t.TempDir(), "s")
		SaveState(path, State{CheckedAt: now.Add(-48 * time.Hour), Latest: "v0.5.0"})
		f.extra["/version.json"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
		if got := up.Hint(ctx, "v0.4.1", path, now, 24*time.Hour); got != "v0.5.0" {
			t.Errorf("hint %q", got)
		}
		up.Hint(ctx, "v0.4.1", path, now.Add(time.Minute), 24*time.Hour)
		if n := f.hits["/version.json"]; n != 1 {
			t.Errorf("failed check repeated: %d", n)
		}
	})
	t.Run("corrupt state", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s")
		_ = os.WriteFile(path, []byte("{nope"), 0o644)
		if st := LoadState(path); !st.CheckedAt.IsZero() || st.Latest != "" {
			t.Errorf("state %+v", st)
		}
		SaveState("", State{}) // no-op, must not panic
	})
	t.Run("state path", func(t *testing.T) {
		if p := StatePath(); p != "" && !strings.HasSuffix(p, filepath.Join("smartdisk", "update-check.json")) {
			t.Errorf("path %q", p)
		}
	})
}
