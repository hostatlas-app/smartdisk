// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/update"
)

// release serves a signed release v9.9.9 for darwin/arm64.
func release(t *testing.T, h *harness) (bin []byte) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	bin = []byte("#!new smartdisk\n")
	sum := sha256.Sum256(bin)
	checksums := []byte(hex.EncodeToString(sum[:]) + "  smartdisk_darwin_arm64\n")
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "smartdisk", "version": "v9.9.9", "released_at": "2026-11-10T08:00:00Z",
				"platforms": map[string]string{"darwin/arm64": srv.URL + "/v9.9.9/smartdisk_darwin_arm64"},
				"checksums": srv.URL + "/v9.9.9/checksums.txt", "signature": srv.URL + "/v9.9.9/checksums.txt.sig",
			})
		case "/v9.9.9/checksums.txt":
			_, _ = w.Write(checksums)
		case "/v9.9.9/checksums.txt.sig":
			_, _ = w.Write([]byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, checksums))))
		case "/v9.9.9/smartdisk_darwin_arm64":
			_, _ = w.Write(bin)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	up := update.New(srv.URL, "smartdisk-test", "darwin/arm64")
	up.PublicKey = base64.StdEncoding.EncodeToString(pub)
	up.RunVersion = func(context.Context, string) (string, error) { return "smartdisk v9.9.9\n", nil }
	h.app.Update = up
	h.app.UpdateStatePath = filepath.Join(t.TempDir(), "state.json")
	return bin
}

func TestUpdateCheck(t *testing.T) {
	h := newHarness(t)
	release(t, h)
	h.expect(t, h.run("update", "-check"), 0, []string{"Installed               v0.5.0", "Latest                  v9.9.9 (released 2026-11-10)",
		"A newer version is available – run `smartdisk update`."}, nil)
	if st := update.LoadState(h.app.UpdateStatePath); st.Latest != "v9.9.9" {
		t.Errorf("state %+v", st)
	}

	h = newHarness(t)
	release(t, h)
	h.app.Version = "v9.9.9"
	h.expect(t, h.run("update"), 0, []string{"smartdisk is up to date."}, nil)

	h = newHarness(t)
	release(t, h)
	h.app.Version = "dev"
	h.expect(t, h.run("update"), 0, []string{"This is a development build – use `smartdisk update -force`"}, nil)

	// Root never writes the user's cache.
	h = newHarness(t).root()
	release(t, h)
	h.run("update", "-check")
	if _, err := os.Stat(h.app.UpdateStatePath); !os.IsNotExist(err) {
		t.Error("state written as root")
	}
}

func TestUpdateInstall(t *testing.T) {
	h := newHarness(t)
	bin := release(t, h)
	exe := filepath.Join(t.TempDir(), "smartdisk")
	if err := os.WriteFile(exe, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	h.app.Executable = func() (string, error) { return exe, nil }
	real, _ := filepath.EvalSymlinks(exe) // /var → /private/var on macOS
	h.output[real+" --version"] = "smartdisk v9.9.9\nCopyright …\n"
	h.expect(t, h.run("update"), 0, []string{"Downloading v9.9.9 for darwin/arm64 …", "origin, signature, checksum and version verified",
		"Updated: smartdisk v9.9.9"}, nil)
	if got, _ := os.ReadFile(exe); string(got) != string(bin) {
		t.Errorf("binary %q", got)
	}

	// Wrong version reported by the new binary: nothing is replaced.
	h = newHarness(t)
	release(t, h)
	h.app.Update.RunVersion = func(context.Context, string) (string, error) { return "smartdisk v0.1.0", nil }
	exe2 := filepath.Join(t.TempDir(), "smartdisk")
	_ = os.WriteFile(exe2, []byte("old"), 0o755)
	h.app.Executable = func() (string, error) { return exe2, nil }
	h.app.Version = "dev"
	h.expect(t, h.run("update", "-force"), 1, nil, []string{"refusing to update"})
	if got, _ := os.ReadFile(exe2); string(got) != "old" {
		t.Error("binary replaced after a failed check")
	}

	// Not writable: sudo install is used.
	if os.Geteuid() != 0 {
		h = newHarness(t)
		release(t, h)
		dir := t.TempDir()
		exe3 := filepath.Join(dir, "smartdisk")
		_ = os.WriteFile(exe3, []byte("old"), 0o755)
		_ = os.Chmod(dir, 0o555)
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		h.app.Executable = func() (string, error) { return exe3, nil }
		h.expect(t, h.run("update"), 0, []string{"is not writable – using sudo"}, nil)
		if len(h.runs) != 1 || h.runs[0][:len("sudo install -m 755 ")] != "sudo install -m 755 " {
			t.Errorf("runs %v", h.runs)
		}
		h = newHarness(t)
		release(t, h)
		h.runErr = errors.New("sudo: a password is required")
		h.app.Executable = func() (string, error) { return exe3, nil }
		h.expect(t, h.run("update"), 1, nil, []string{"Error replacing"})
	}

	h = newHarness(t)
	release(t, h)
	h.app.Executable = func() (string, error) { return "", errors.New("no executable") }
	h.expect(t, h.run("update"), 1, nil, []string{"Error: no executable"})
}

func TestUpdateHint(t *testing.T) {
	h := newHarness(t)
	release(t, h)
	h.app.StderrTTY = true
	h.expect(t, h.run("list"), 0, nil, []string{"smartdisk v9.9.9 is available (you have v0.5.0) – run `smartdisk update`"})

	// Not after update/--version, not for dev builds, not when disabled.
	for _, tc := range []struct {
		args []string
		mod  func(h *harness)
	}{
		{[]string{"--version"}, nil},
		{[]string{"list"}, func(h *harness) { h.app.Version = "dev" }},
		{[]string{"list"}, func(h *harness) { h.app.StderrTTY = false }},
		{[]string{"list"}, func(h *harness) { h.app.Euid = 0 }},
		{[]string{"list"}, func(h *harness) {
			h.app.Getenv = func(k string) string { return map[string]string{"SMARTDISK_NO_UPDATE_CHECK": "1"}[k] }
		}},
	} {
		h := newHarness(t)
		release(t, h)
		h.app.StderrTTY = true
		if tc.mod != nil {
			tc.mod(h)
		}
		h.run(tc.args...)
		if h.err() != "" {
			t.Errorf("%v: hint printed: %q", tc.args, h.err())
		}
	}
}

// appEngine puts a smartdisk inside SmartDisk.app/Contents/Helpers and a
// link to it in a bin folder, as "Install Command Line Tool" does.
func appEngine(t *testing.T) (app, link string) {
	t.Helper()
	root := t.TempDir()
	app = filepath.Join(root, "SmartDisk.app")
	helpers := filepath.Join(app, "Contents", "Helpers")
	if err := os.MkdirAll(helpers, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(helpers, "smartdisk"), []byte("app engine"), 0o755); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	_ = os.Mkdir(bin, 0o755)
	link = filepath.Join(bin, "smartdisk")
	if err := os.Symlink(filepath.Join(helpers, "smartdisk"), link); err != nil {
		t.Fatal(err)
	}
	app, _ = filepath.EvalSymlinks(app)
	return app, link
}

func TestUpdateInsideApp(t *testing.T) {
	app, link := appEngine(t)
	for _, args := range [][]string{{"update"}, {"update", "-check"}, {"update", "-force"}} {
		h := newHarness(t)
		release(t, h)
		h.app.Executable = func() (string, error) { return link, nil }
		h.expect(t, h.run(args...), 0, []string{"This smartdisk is part of " + app + " and is updated together with the app.",
			"Check for Updates…"}, nil)
		if got, _ := os.ReadFile(link); string(got) != "app engine" {
			t.Errorf("%v replaced the app's engine: %q", args, got)
		}
	}

	// No daily hint either: Sparkle does that.
	h := newHarness(t)
	release(t, h)
	h.app.StderrTTY = true
	h.app.Executable = func() (string, error) { return link, nil }
	h.run("list")
	if h.err() != "" {
		t.Errorf("hint printed: %q", h.err())
	}
}

func TestUpdateNotAnAppBundle(t *testing.T) {
	// A Helpers folder outside an .app is an ordinary install.
	root := t.TempDir()
	exe := filepath.Join(root, "Tools", "Contents", "Helpers", "smartdisk")
	_ = os.MkdirAll(filepath.Dir(exe), 0o755)
	_ = os.WriteFile(exe, []byte("old"), 0o755)
	h := newHarness(t)
	release(t, h)
	h.app.Executable = func() (string, error) { return exe, nil }
	h.expect(t, h.run("update", "-check"), 0, []string{"A newer version is available"}, nil)
}

func TestUpdateHomebrew(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "Cellar", "smartdisk", "0.6.1", "bin", "smartdisk")
	_ = os.MkdirAll(filepath.Dir(exe), 0o755)
	_ = os.WriteFile(exe, []byte("brew copy"), 0o755)
	link := filepath.Join(root, "bin", "smartdisk")
	_ = os.MkdirAll(filepath.Dir(link), 0o755)
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"update"}, {"update", "-check"}} {
		h := newHarness(t)
		release(t, h)
		h.app.Executable = func() (string, error) { return link, nil }
		h.expect(t, h.run(args...), 0, []string{"Latest                  v9.9.9", "run `brew upgrade smartdisk`"}, nil)
		if got, _ := os.ReadFile(exe); string(got) != "brew copy" {
			t.Errorf("%v replaced Homebrew's binary", args)
		}
	}
	// Up to date: only the note how to update.
	h := newHarness(t)
	release(t, h)
	h.app.Version = "v9.9.9"
	h.app.Executable = func() (string, error) { return link, nil }
	h.expect(t, h.run("update"), 0, []string{"smartdisk is up to date."}, nil)

	// -force still does not replace it.
	h = newHarness(t)
	release(t, h)
	h.app.Executable = func() (string, error) { return link, nil }
	h.expect(t, h.run("update", "-force"), 0, []string{"brew upgrade smartdisk"}, nil)
	if got, _ := os.ReadFile(exe); string(got) != "brew copy" {
		t.Error("-force replaced Homebrew's binary")
	}

	// The daily hint names brew.
	h = newHarness(t)
	release(t, h)
	h.app.StderrTTY = true
	h.app.Executable = func() (string, error) { return link, nil }
	h.expect(t, h.run("list"), 0, nil, []string{"smartdisk v9.9.9 is available (you have v0.5.0) – run `brew upgrade smartdisk`"})
}
