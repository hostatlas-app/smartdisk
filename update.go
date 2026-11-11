// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package main

// Self-update from the release bucket (releases.smartdisk.io).
//
// Trust chain: version.json → checksums.txt, verified with the Ed25519 public
// key compiled into this binary (release/release.pub) → SHA-256 of the binary.
// A manipulated bucket (binary *and* checksums.txt replaced) is still rejected,
// because only the release workflow holds the private signing key.

import (
	"bufio"
	"crypto/ed25519"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

//go:embed release/release.pub
var releasePublicKey string

const defaultReleaseURL = "https://releases.smartdisk.io"

func releaseBaseURL() string {
	if u := strings.TrimRight(os.Getenv("SMARTDISK_BASE_URL"), "/"); u != "" {
		return u
	}
	return defaultReleaseURL
}

// releaseManifest is version.json (see tools/releaselayout).
type releaseManifest struct {
	Name       string            `json:"name"`
	Version    string            `json:"version"`
	ReleasedAt time.Time         `json:"released_at"`
	Platforms  map[string]string `json:"platforms"`
	Checksums  string            `json:"checksums"`
	Signature  string            `json:"signature"`
}

var updateClient = &http.Client{Timeout: 60 * time.Second}

func httpGet(url string, limit int64) ([]byte, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "smartdisk/"+version)
	resp, err := updateClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s: response too large", url)
	}
	return b, nil
}

func fetchManifest(base string) (*releaseManifest, error) {
	b, err := httpGet(base+"/version.json", 64<<10)
	if err != nil {
		return nil, err
	}
	var m releaseManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("version.json: %w", err)
	}
	if m.Name != "smartdisk" || m.Version == "" {
		return nil, errors.New("version.json does not describe a smartdisk release")
	}
	return &m, nil
}

// semver parses vMAJOR.MINOR.PATCH[-pre]; ok=false for anything else ("dev").
func semver(v string) (nums [3]int, pre string, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexByte(v, '-'); i >= 0 {
		v, pre = v[:i], v[i+1:]
	}
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return nums, "", false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return nums, "", false
		}
		nums[i] = n
	}
	return nums, pre, true
}

// compareVersions returns -1, 0 or 1; a pre-release sorts before its release.
func compareVersions(a, b string) int {
	na, pa, _ := semver(a)
	nb, pb, _ := semver(b)
	for i := 0; i < 3; i++ {
		if na[i] != nb[i] {
			if na[i] < nb[i] {
				return -1
			}
			return 1
		}
	}
	switch {
	case pa == pb:
		return 0
	case pa == "":
		return 1
	case pb == "":
		return -1
	case pa < pb:
		return -1
	}
	return 1
}

// verifyChecksums checks the Ed25519 signature of checksums.txt.
func verifyChecksums(pubB64 string, checksums, sigB64 []byte) error {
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

// checksumFor returns the SHA-256 listed for name in checksums.txt.
func checksumFor(checksums []byte, name string) (string, error) {
	sc := bufio.NewScanner(strings.NewReader(string(checksums)))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 2 && f[1] == name {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("%s is not listed in checksums.txt", name)
}

// downloadVerified fetches the binary for this platform and verifies it.
func downloadVerified(m *releaseManifest, pub string) ([]byte, error) {
	platform := runtime.GOOS + "/" + runtime.GOARCH
	url := m.Platforms[platform]
	if url == "" {
		return nil, fmt.Errorf("release %s has no binary for %s", m.Version, platform)
	}
	name := url[strings.LastIndexByte(url, '/')+1:]
	checksums, err := httpGet(m.Checksums, 64<<10)
	if err != nil {
		return nil, err
	}
	sig, err := httpGet(m.Signature, 4<<10)
	if err != nil {
		return nil, err
	}
	if err := verifyChecksums(pub, checksums, sig); err != nil {
		return nil, err
	}
	want, err := checksumFor(checksums, name)
	if err != nil {
		return nil, err
	}
	bin, err := httpGet(url, 200<<20)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(bin)
	if got := hex.EncodeToString(sum[:]); got != want {
		return nil, fmt.Errorf("checksum mismatch for %s – refusing to update", name)
	}
	return bin, nil
}

// replaceExecutable atomically swaps target for the new binary. When the
// directory is not writable (e.g. /usr/local/bin), sudo is used.
func replaceExecutable(target string, bin []byte) error {
	dir := filepath.Dir(target)
	if f, err := os.CreateTemp(dir, ".smartdisk-update-*"); err == nil {
		tmp := f.Name()
		_, werr := f.Write(bin)
		cerr := f.Close()
		if werr == nil && cerr == nil {
			if err := os.Chmod(tmp, 0o755); err == nil {
				if err := os.Rename(tmp, target); err == nil {
					return nil
				}
			}
		}
		os.Remove(tmp)
	}
	// Not writable: stage in a temp dir and let sudo install it.
	f, err := os.CreateTemp("", "smartdisk-update-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(bin); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Printf("%s is not writable – using sudo (it may ask for your password)…\n", dir)
	cmd := exec.Command("sudo", "install", "-m", "755", tmp, target)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

func currentExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

func cmdUpdate(args []string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	check := fs.Bool("check", false, "only check whether a newer version exists")
	force := fs.Bool("force", false, "reinstall even if this version is current (also for development builds)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: smartdisk update [-check] [-force]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	base := releaseBaseURL()
	m, err := fetchManifest(base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error: cannot read the latest release:", err)
		return 1
	}
	saveUpdateState(m.Version)

	_, _, released := semver(version)
	newer := !released || compareVersions(m.Version, version) > 0
	row("Installed", versionString())
	row("Latest", fmt.Sprintf("%s (released %s)", m.Version, m.ReleasedAt.Format("2006-01-02")))
	switch {
	case !released && !*force:
		fmt.Println("\nThis is a development build – use `smartdisk update -force` to install the latest release.")
		return 0
	case !newer && !*force:
		fmt.Println("\n" + col(cGreen, "smartdisk is up to date."))
		return 0
	case *check:
		fmt.Println("\n" + col(cYellow, "A newer version is available – run `smartdisk update`."))
		return 0
	}

	target, err := currentExecutable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		return 1
	}
	fmt.Printf("\nDownloading %s for %s/%s …\n", m.Version, runtime.GOOS, runtime.GOARCH)
	bin, err := downloadVerified(m, releasePublicKey)
	if err != nil {
		fmt.Fprintln(os.Stderr, col(cRed, "Error: "+err.Error()))
		return 1
	}
	fmt.Println(col(cDim, "  signature and checksum verified"))
	if err := replaceExecutable(target, bin); err != nil {
		fmt.Fprintln(os.Stderr, col(cRed, "Error replacing "+target+": "+err.Error()))
		return 1
	}
	out, _ := exec.Command(target, "--version").Output()
	fmt.Printf("%s %s\n", col(cGreen, "Updated:"), strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0])
	return 0
}

// ---- daily "new version available" hint -------------------------------------------

type updateState struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    string    `json:"latest"`
}

func updateStatePath() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "smartdisk", "update-check.json")
}

func saveUpdateState(latest string) {
	p := updateStatePath()
	if p == "" || os.Geteuid() == 0 { // never write root-owned files into the user's cache
		return
	}
	b, _ := json.Marshal(updateState{CheckedAt: time.Now(), Latest: latest})
	if os.MkdirAll(filepath.Dir(p), 0o755) == nil {
		os.WriteFile(p, b, 0o644)
	}
}

// updateHint prints a one-line hint when a newer release exists. The release
// bucket is asked at most once per day, with a short timeout; it never runs
// for development builds, under sudo, outside a terminal or when
// SMARTDISK_NO_UPDATE_CHECK is set.
func updateHint() {
	if _, _, ok := semver(version); !ok || os.Geteuid() == 0 || !isTerminal(os.Stderr) ||
		os.Getenv("SMARTDISK_NO_UPDATE_CHECK") != "" {
		return
	}
	p := updateStatePath()
	if p == "" {
		return
	}
	var st updateState
	if b, err := os.ReadFile(p); err == nil {
		json.Unmarshal(b, &st)
	}
	if time.Since(st.CheckedAt) > 24*time.Hour {
		prev := updateClient.Timeout
		updateClient.Timeout = 2 * time.Second
		m, err := fetchManifest(releaseBaseURL())
		updateClient.Timeout = prev
		if err != nil {
			saveUpdateState(st.Latest) // do not retry on every run when offline
			return
		}
		st.Latest = m.Version
		saveUpdateState(st.Latest)
	}
	if st.Latest != "" && compareVersions(st.Latest, version) > 0 {
		fmt.Fprintln(os.Stderr, col(cYellow, fmt.Sprintf("smartdisk %s is available (you have %s) – run `smartdisk update`", st.Latest, version)))
	}
}
