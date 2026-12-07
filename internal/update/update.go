// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package update implements smartdisk's signature-verified self-update from
// the release bucket (releases.smartdisk.io).
//
// Trust chain: version.json → checksums.txt, verified with the Ed25519 public
// key compiled into the binary → SHA-256 of the binary → the new binary must
// report the announced version. All downloads must come over HTTPS from the
// server version.json was loaded from, inside the folder of that version.
package update

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// PublicKey is the release signing key (base64 Ed25519), compiled in.
//
//go:embed release.pub
var PublicKey string

// DefaultURL is the public address of the release bucket.
const DefaultURL = "https://releases.smartdisk.io"

// Manifest is version.json (see tools/releaselayout).
type Manifest struct {
	Name       string            `json:"name"`
	Version    string            `json:"version"`
	ReleasedAt time.Time         `json:"released_at"`
	Platforms  map[string]string `json:"platforms"`
	Checksums  string            `json:"checksums"`
	Signature  string            `json:"signature"`
	base       string            // where version.json came from: the origin of all downloads
}

// Updater checks for and downloads releases.
type Updater struct {
	BaseURL   string
	PublicKey string // base64 Ed25519
	UserAgent string
	Platform  string // "darwin/arm64"
	HTTP      *http.Client
	// RunVersion runs a binary with --version and returns its output
	// (exec by default; replaceable in tests).
	RunVersion func(ctx context.Context, path string) (string, error)
}

// New returns an updater with secure defaults (redirects stay on the same host).
func New(baseURL, userAgent, platform string) *Updater {
	if baseURL = strings.TrimRight(baseURL, "/"); baseURL == "" {
		baseURL = DefaultURL
	}
	return &Updater{
		BaseURL: baseURL, PublicKey: PublicKey, UserAgent: userAgent, Platform: platform,
		HTTP:       &http.Client{Timeout: 60 * time.Second, CheckRedirect: sameHostRedirects},
		RunVersion: execVersion,
	}
}

// sameHostRedirects refuses redirects to another scheme or host, so a
// download can never be bounced to a foreign server.
func sameHostRedirects(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	if req.URL.Scheme != via[0].URL.Scheme || req.URL.Host != via[0].URL.Host {
		return fmt.Errorf("refusing redirect to %s://%s", req.URL.Scheme, req.URL.Host)
	}
	return nil
}

func execVersion(ctx context.Context, path string) (string, error) {
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	return string(out), err
}

// isLoopback allows plain HTTP for local tests (127.0.0.1, ::1, localhost) only.
func isLoopback(host string) bool {
	h, _, err := net.SplitHostPort(host)
	if err != nil {
		h = host
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// checkOrigin makes sure a release base URL uses HTTPS (or loopback HTTP).
func checkOrigin(base string) (*url.URL, error) {
	b, err := url.Parse(base)
	if err != nil || b.Host == "" {
		return nil, fmt.Errorf("invalid release URL %q", base)
	}
	if b.Scheme != "https" && (b.Scheme != "http" || !isLoopback(b.Host)) {
		return nil, fmt.Errorf("release URL must use HTTPS: %s", base)
	}
	return b, nil
}

// checkAssetURL verifies that a download URL from version.json points to
// <base>/<version>/<file> on the same server as version.json.
func checkAssetURL(base, ver, raw string) error {
	b, err := checkOrigin(base)
	if err != nil {
		return err
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid download URL %q", raw)
	}
	if u.Scheme != b.Scheme || u.Host != b.Host {
		return fmt.Errorf("download URL %s is not on %s://%s – refusing to update", raw, b.Scheme, b.Host)
	}
	dir := strings.TrimRight(b.Path, "/") + "/" + ver + "/"
	file, inDir := strings.CutPrefix(u.Path, dir)
	if !inDir || file == "" || strings.ContainsAny(file, "/\\") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("download URL %s is outside %s – refusing to update", raw, dir)
	}
	return nil
}

func (up *Updater) get(ctx context.Context, rawURL string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", up.UserAgent)
	resp, err := up.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", rawURL, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s: response too large", rawURL)
	}
	return b, nil
}

// Latest reads version.json.
func (up *Updater) Latest(ctx context.Context) (*Manifest, error) {
	if _, err := checkOrigin(up.BaseURL); err != nil {
		return nil, err
	}
	b, err := up.get(ctx, up.BaseURL+"/version.json", 64<<10)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("version.json: %w", err)
	}
	if m.Name != "smartdisk" || m.Version == "" {
		return nil, errors.New("version.json does not describe a smartdisk release")
	}
	if !strings.HasPrefix(m.Version, "v") || !IsRelease(m.Version) {
		return nil, fmt.Errorf("version.json has an invalid version %q", m.Version)
	}
	m.base = up.BaseURL
	return &m, nil
}

// VerifyChecksums checks the Ed25519 signature of checksums.txt.
func VerifyChecksums(pubB64 string, checksums, sigB64 []byte) error {
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(pubB64))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("embedded release key is invalid")
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigB64)))
	if err != nil || !ed25519.Verify(ed25519.PublicKey(pub), checksums, sig) {
		return errors.New("signature of checksums.txt is INVALID – refusing to update")
	}
	return nil
}

// ChecksumFor returns the SHA-256 listed for name in checksums.txt.
func ChecksumFor(checksums []byte, name string) (string, error) {
	sc := bufio.NewScanner(strings.NewReader(string(checksums)))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 && f[1] == name {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("%s is not listed in checksums.txt", name)
}

// Download fetches the binary for up.Platform and verifies origin,
// signature and checksum. The version is checked separately (CheckVersion).
func (up *Updater) Download(ctx context.Context, m *Manifest) ([]byte, error) {
	binURL := m.Platforms[up.Platform]
	if binURL == "" {
		return nil, fmt.Errorf("release %s has no binary for %s", m.Version, up.Platform)
	}
	for _, u := range []string{binURL, m.Checksums, m.Signature} {
		if err := checkAssetURL(m.base, m.Version, u); err != nil {
			return nil, err
		}
	}
	name := binURL[strings.LastIndexByte(binURL, '/')+1:]
	checksums, err := up.get(ctx, m.Checksums, 64<<10)
	if err != nil {
		return nil, err
	}
	sig, err := up.get(ctx, m.Signature, 4<<10)
	if err != nil {
		return nil, err
	}
	if err := VerifyChecksums(up.PublicKey, checksums, sig); err != nil {
		return nil, err
	}
	want, err := ChecksumFor(checksums, name)
	if err != nil {
		return nil, err
	}
	bin, err := up.get(ctx, binURL, 200<<20)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(bin)
	if hex.EncodeToString(sum[:]) != want {
		return nil, fmt.Errorf("checksum mismatch for %s – refusing to update", name)
	}
	return bin, nil
}

// CheckVersion runs the verified binary once and makes sure it reports the
// announced version. The signature covers checksums.txt, not version.json –
// without this check an old, genuinely signed release could be passed off as
// a newer one.
func (up *Updater) CheckVersion(ctx context.Context, bin []byte, want string) error {
	f, err := os.CreateTemp("", "smartdisk-verify-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, werr := f.Write(bin)
	if err := errors.Join(werr, f.Close(), os.Chmod(tmp, 0o755)); err != nil { //nolint:gosec // G302: the binary must be executable
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := up.RunVersion(ctx, tmp)
	if err != nil {
		return fmt.Errorf("the downloaded binary does not run: %w", err)
	}
	first := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	if f := strings.Fields(first); len(f) < 2 || f[0] != "smartdisk" || f[1] != want {
		return fmt.Errorf("the downloaded binary reports %q instead of smartdisk %s – refusing to update", first, want)
	}
	return nil
}

// Replace atomically swaps target for the new binary. When the directory is
// not writable (e.g. /usr/local/bin), privileged(tmp, target) is called with
// a staged copy (the CLI runs `sudo install` there).
func Replace(target string, bin []byte, privileged func(tmp, target string) error) error {
	dir := filepath.Dir(target)
	if f, err := os.CreateTemp(dir, ".smartdisk-update-*"); err == nil {
		tmp := f.Name()
		_, werr := f.Write(bin)
		err := errors.Join(werr, f.Close(), os.Chmod(tmp, 0o755)) //nolint:gosec // G302: the installed binary must be executable
		if err == nil {
			err = os.Rename(tmp, target)
		}
		if err == nil {
			return nil
		}
		_ = os.Remove(tmp) // best effort; the rename failed
	}
	f, err := os.CreateTemp("", "smartdisk-update-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	_, werr := f.Write(bin)
	if err := errors.Join(werr, f.Close()); err != nil {
		return err
	}
	if privileged == nil {
		return fmt.Errorf("%s is not writable", dir)
	}
	return privileged(tmp, target)
}
