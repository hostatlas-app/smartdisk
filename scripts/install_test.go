// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package scripts holds end-to-end tests of install.sh against a local
// release server (no network, nothing installed outside a temp directory).
package scripts

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

type bucket struct {
	mu       sync.Mutex
	files    map[string][]byte // path → content
	requests []string
}

func (b *bucket) set(path string, data []byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.files[path] = data
}

func (b *bucket) del(path string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.files, path)
}

func (b *bucket) requested() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.requests...)
}

func newBucket(t *testing.T) (*bucket, string) {
	b := &bucket{files: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.requests = append(b.requests, r.URL.Path)
		data, ok := b.files[r.URL.Path]
		b.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return b, srv.URL
}

// Test signing key; install.sh gets its public half in SMARTDISK_PUBLIC_KEY.
var testPub, testPriv = func() (ed25519.PublicKey, ed25519.PrivateKey) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		panic(err)
	}
	return pub, priv
}()

func sign(data []byte) []byte {
	return []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(testPriv, data)) + "\n")
}

// release publishes a binary, its checksum list and the list's signature under /<version>/.
func (b *bucket) release(version, name string, bin []byte) {
	sum := sha256.Sum256(bin)
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + name + "\n" +
		strings.Repeat("0", 64) + "  smartdisk-freebsd-amd64\n")
	b.set("/"+version+"/"+name, bin)
	b.set("/"+version+"/checksums.txt", sums)
	b.set("/"+version+"/checksums.txt.sig", sign(sums))
}

// ed25519OpenSSL is an openssl that can check Ed25519 signatures (OpenSSL 3
// or later), "" if there is none – install.sh then only warns.
func ed25519OpenSSL() string {
	for _, o := range []string{"openssl", "/opt/homebrew/bin/openssl", "/usr/local/bin/openssl", "/opt/homebrew/opt/openssl@3/bin/openssl"} {
		out, err := exec.Command(o, "version").Output()
		if err != nil {
			continue
		}
		v := string(out)
		if strings.HasPrefix(v, "OpenSSL ") && !strings.HasPrefix(v, "OpenSSL 1.") && !strings.HasPrefix(v, "OpenSSL 0.") {
			return o
		}
	}
	return ""
}

func requireOpenSSL(t *testing.T) string {
	t.Helper()
	o := ed25519OpenSSL()
	if o == "" {
		t.Skip("no OpenSSL with Ed25519 here")
	}
	return o
}

func hostName() string {
	arch := runtime.GOARCH
	return "smartdisk-" + runtime.GOOS + "-" + arch
}

// fakeUname puts a `uname` that reports os/machine first on PATH.
func fakeUname(t *testing.T, sys, machine string) string {
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$1\" in -s) echo " + sys + " ;; -m) echo " + machine + " ;; *) echo " + sys + " ;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "uname"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

type result struct {
	out  string
	code int
	dir  string
}

func runInstall(t *testing.T, base string, env ...string) result {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "bin")
	cmd := exec.Command("sh", "install.sh")
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		"SMARTDISK_BASE_URL=" + base, "SMARTDISK_INSTALL_DIR=" + dir,
		"SMARTDISK_PUBLIC_KEY=" + base64.StdEncoding.EncodeToString(testPub),
	}, env...)
	out, err := cmd.CombinedOutput()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{string(out), code, dir}
}

func requireDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("install.sh installs the macOS and Linux binaries")
	}
}

func TestInstallLatest(t *testing.T) {
	requireDarwin(t)
	b, base := newBucket(t)
	bin := []byte("#!/bin/sh\necho smartdisk test\n")
	b.release("latest", hostName(), bin)
	r := runInstall(t, base)
	if r.code != 0 {
		t.Fatalf("exit %d:\n%s", r.code, r.out)
	}
	got, err := os.ReadFile(filepath.Join(r.dir, "smartdisk"))
	if err != nil || string(got) != string(bin) {
		t.Fatalf("installed %q, %v", got, err)
	}
	if st, _ := os.Stat(filepath.Join(r.dir, "smartdisk")); st.Mode().Perm() != 0o755 {
		t.Errorf("mode %v", st.Mode())
	}
	for _, want := range []string{"Downloading smartdisk (latest, " + runtime.GOOS + "/", "Installed smartdisk to " + r.dir, "is not on your PATH"} {
		if !strings.Contains(r.out, want) {
			t.Errorf("output lacks %q:\n%s", want, r.out)
		}
	}
}

func TestInstallPinnedVersion(t *testing.T) {
	requireDarwin(t)
	b, base := newBucket(t)
	b.release("v1.2.3", hostName(), []byte("v1.2.3"))
	r := runInstall(t, base, "SMARTDISK_VERSION=v1.2.3")
	if r.code != 0 {
		t.Fatalf("exit %d:\n%s", r.code, r.out)
	}
	for _, p := range b.requested() {
		if !strings.HasPrefix(p, "/v1.2.3/") {
			t.Errorf("request outside the pinned version: %s", p)
		}
	}
}

func TestInstallRefusesBadDownloads(t *testing.T) {
	requireDarwin(t)
	cases := map[string]func(b *bucket){
		"checksum mismatch": func(b *bucket) {
			b.release("latest", hostName(), []byte("good"))
			b.set("/latest/"+hostName(), []byte("tampered"))
		},
		"binary not listed": func(b *bucket) {
			b.release("latest", hostName(), []byte("good"))
			b.set("/latest/checksums.txt", []byte(strings.Repeat("a", 64)+"  smartdisk-freebsd-amd64\n"))
		},
		"binary missing": func(b *bucket) {
			b.release("latest", hostName(), []byte("good"))
			b.del("/latest/" + hostName())
		},
		"checksums missing": func(b *bucket) {
			b.release("latest", hostName(), []byte("good"))
			b.del("/latest/checksums.txt")
		},
		"signature missing": func(b *bucket) {
			b.release("latest", hostName(), []byte("good"))
			b.del("/latest/checksums.txt.sig")
		},
		"name is only a prefix": func(b *bucket) {
			sum := sha256.Sum256([]byte("good"))
			b.set("/latest/"+hostName(), []byte("good"))
			b.set("/latest/checksums.txt", []byte(hex.EncodeToString(sum[:])+"  "+hostName()+".old\n"))
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			b, base := newBucket(t)
			setup(b)
			r := runInstall(t, base)
			if r.code == 0 {
				t.Fatalf("installed anyway:\n%s", r.out)
			}
			if _, err := os.Stat(filepath.Join(r.dir, "smartdisk")); err == nil {
				t.Error("binary left in the install directory")
			}
		})
	}
}

func TestInstallPlatforms(t *testing.T) {
	cases := []struct{ sys, machine, want string }{
		{"FreeBSD", "amd64", "unsupported OS FreeBSD"},
		{"Darwin", "riscv64", "unsupported architecture riscv64"},
	}
	for _, c := range cases {
		t.Run(c.sys+"/"+c.machine, func(t *testing.T) {
			_, base := newBucket(t)
			r := runInstall(t, base, "PATH="+fakeUname(t, c.sys, c.machine)+":"+os.Getenv("PATH"))
			if r.code != 1 || !strings.Contains(r.out, c.want) {
				t.Errorf("exit %d:\n%s", r.code, r.out)
			}
		})
	}
	// Both systems and both spellings of the architectures map to the
	// release names.
	for _, sys := range []string{"Darwin", "Linux"} {
		for machine, arch := range map[string]string{"x86_64": "amd64", "aarch64": "arm64"} {
			b, base := newBucket(t)
			name := "smartdisk-" + strings.ToLower(sys) + "-" + arch
			b.release("latest", name, []byte(arch))
			r := runInstall(t, base, "PATH="+fakeUname(t, sys, machine)+":"+os.Getenv("PATH"))
			if r.code != 0 || !strings.Contains(r.out, "/"+arch+")") {
				t.Errorf("%s %s: exit %d:\n%s", sys, machine, r.code, r.out)
			}
			if got, _ := os.ReadFile(filepath.Join(r.dir, "smartdisk")); string(got) != arch {
				t.Errorf("%s %s installed %q", sys, machine, got)
			}
			if (sys == "Linux") != strings.Contains(r.out, "reading SMART on Linux needs root") {
				t.Errorf("%s next steps:\n%s", sys, r.out)
			}
		}
	}
}

func TestShellSyntax(t *testing.T) {
	for _, f := range []string{"install.sh", "publish-r2.sh"} {
		if out, err := exec.Command("sh", "-n", f).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", f, err, out)
		}
	}
}

// A tampered binary with a checksum list to match is caught by the signature.
func TestInstallRefusesBadSignature(t *testing.T) {
	requireDarwin(t)
	o := requireOpenSSL(t)
	cases := map[string]func(b *bucket){
		"list replaced": func(b *bucket) {
			b.release("latest", hostName(), []byte("good"))
			evil := []byte("evil")
			sum := sha256.Sum256(evil)
			b.set("/latest/"+hostName(), evil)
			b.set("/latest/checksums.txt", []byte(hex.EncodeToString(sum[:])+"  "+hostName()+"\n"))
		},
		"signed by another key": func(b *bucket) {
			b.release("latest", hostName(), []byte("good"))
			_, other, _ := ed25519.GenerateKey(rand.Reader)
			sums := b.files["/latest/checksums.txt"]
			b.set("/latest/checksums.txt.sig", []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(other, sums))))
		},
		"signature is garbage": func(b *bucket) {
			b.release("latest", hostName(), []byte("good"))
			b.set("/latest/checksums.txt.sig", []byte(base64.StdEncoding.EncodeToString(make([]byte, 64))))
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			b, base := newBucket(t)
			setup(b)
			r := runInstall(t, base, "SMARTDISK_OPENSSL="+o)
			if r.code == 0 || !strings.Contains(r.out, "release signature does not match") {
				t.Fatalf("exit %d:\n%s", r.code, r.out)
			}
			if _, err := os.Stat(filepath.Join(r.dir, "smartdisk")); err == nil {
				t.Error("binary left in the install directory")
			}
		})
	}
}

func TestInstallVerifiesSignature(t *testing.T) {
	requireDarwin(t)
	o := requireOpenSSL(t)
	b, base := newBucket(t)
	b.release("latest", hostName(), []byte("good"))
	r := runInstall(t, base, "SMARTDISK_OPENSSL="+o, "SMARTDISK_REQUIRE_SIGNATURE=1")
	if r.code != 0 || !strings.Contains(r.out, "Release signature verified.") || strings.Contains(r.out, "Warning") {
		t.Fatalf("exit %d:\n%s", r.code, r.out)
	}
}

// Without an Ed25519-capable openssl the installer warns, or refuses when
// the signature is required.
func TestInstallWithoutVerifier(t *testing.T) {
	requireDarwin(t)
	b, base := newBucket(t)
	b.release("latest", hostName(), []byte("good"))
	none := filepath.Join(t.TempDir(), "no-openssl")
	r := runInstall(t, base, "SMARTDISK_OPENSSL="+none)
	if r.code != 0 || !strings.Contains(r.out, "release signature could not be checked") {
		t.Fatalf("exit %d:\n%s", r.code, r.out)
	}
	r = runInstall(t, base, "SMARTDISK_OPENSSL="+none, "SMARTDISK_REQUIRE_SIGNATURE=1")
	if r.code == 0 || !strings.Contains(r.out, "cannot check the release signature") {
		t.Fatalf("exit %d:\n%s", r.code, r.out)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "smartdisk")); err == nil {
		t.Error("installed although the signature was required")
	}
}

// install.sh carries the same release key as smartdisk update.
func TestInstallKeyMatchesReleaseKey(t *testing.T) {
	pub, err := os.ReadFile("../internal/update/release.pub")
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	want := `PUBLIC_KEY="${SMARTDISK_PUBLIC_KEY:-` + strings.TrimSpace(string(pub)) + `}"`
	if !strings.Contains(string(script), want) {
		t.Errorf("install.sh lacks %s", want)
	}
}
