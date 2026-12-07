// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Command releaselayout assembles the release bucket contents for one
// GoReleaser build:
//
//	<out>/<tag>/smartdisk-<os>-<arch>, checksums.txt, checksums.txt.sig, version.json
//	<out>/latest/   (same files)
//	<out>/version.json
//	<out>/install.sh
//
//	go run ./tools/releaselayout -dist dist -out dist/publish -base "$R2_BASE_URL"
//
// scripts/publish-r2.sh uploads the result; nothing here touches the network.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultBaseURL is the public address of the release bucket.
const DefaultBaseURL = "https://releases.smartdisk.io"

// Manifest is version.json – the same shape for every HostAtlas/xport CLI.
type Manifest struct {
	Name       string            `json:"name"`
	Version    string            `json:"version"`
	ReleasedAt time.Time         `json:"released_at"`
	Repo       string            `json:"repo"`
	Install    string            `json:"install"`
	Platforms  map[string]string `json:"platforms"`
	Checksums  string            `json:"checksums"`
	Signature  string            `json:"signature"`
	Latest     map[string]string `json:"latest"`
}

type metadata struct {
	ProjectName string    `json:"project_name"`
	Tag         string    `json:"tag"`
	Date        time.Time `json:"date"`
}

type artifact struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Type   string `json:"type"`
	Goos   string `json:"goos"`
	Goarch string `json:"goarch"`
}

type options struct {
	dist, out, base, repo, scripts string
}

func layout(o options) (*Manifest, error) {
	var meta metadata
	if err := readJSON(filepath.Join(o.dist, "metadata.json"), &meta); err != nil {
		return nil, err
	}
	var arts []artifact
	if err := readJSON(filepath.Join(o.dist, "artifacts.json"), &arts); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(meta.Tag, "v") {
		return nil, fmt.Errorf("tag %q does not start with v", meta.Tag)
	}
	base := strings.TrimRight(o.base, "/")
	m := &Manifest{
		Name: meta.ProjectName, Version: meta.Tag, ReleasedAt: meta.Date.UTC().Truncate(time.Second), Repo: o.repo,
		Install:   "curl -fsSL " + base + "/install.sh | sh",
		Platforms: map[string]string{}, Latest: map[string]string{},
	}
	files := map[string]string{} // published name → local path
	prefix := meta.ProjectName + "-"
	for _, a := range arts {
		switch {
		case a.Type == "Binary" && a.Goos != "" && strings.HasPrefix(a.Name, prefix) &&
			strings.Contains(a.Name, "-"+a.Goos+"-"+a.Goarch):
			// Only the renamed per-platform binaries; GoReleaser also lists raw build outputs.
			files[a.Name] = a.Path
			m.Platforms[a.Goos+"/"+a.Goarch] = base + "/" + meta.Tag + "/" + a.Name
			m.Latest[a.Goos+"/"+a.Goarch] = base + "/latest/" + a.Name
		case a.Type == "Checksum" || a.Type == "Signature":
			files[a.Name] = a.Path
		}
	}
	if len(m.Platforms) == 0 || files["checksums.txt"] == "" || files["checksums.txt.sig"] == "" {
		return nil, errors.New("dist lacks binaries, checksums.txt or checksums.txt.sig")
	}
	m.Checksums, m.Signature = base+"/"+meta.Tag+"/checksums.txt", base+"/"+meta.Tag+"/checksums.txt.sig"
	m.Latest["checksums"], m.Latest["signature"] = base+"/latest/checksums.txt", base+"/latest/checksums.txt.sig"

	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	raw = append(raw, '\n')
	for _, dir := range []string{meta.Tag, "latest"} {
		for name, src := range files {
			if err := copyFile(src, filepath.Join(o.out, dir, name)); err != nil {
				return nil, err
			}
		}
		if err := os.WriteFile(filepath.Join(o.out, dir, "version.json"), raw, 0o644); err != nil {
			return nil, err
		}
	}
	if err := copyFile(filepath.Join(o.scripts, "install.sh"), filepath.Join(o.out, "install.sh")); err != nil {
		return nil, err
	}
	return m, os.WriteFile(filepath.Join(o.out, "version.json"), raw, 0o644)
}

func readJSON(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close() // the copy error is the one to report
		return err
	}
	return out.Close()
}

func run(args []string) error {
	fs := flag.NewFlagSet("releaselayout", flag.ContinueOnError)
	var o options
	fs.StringVar(&o.dist, "dist", "dist", "GoReleaser dist directory")
	fs.StringVar(&o.out, "out", "dist/publish", "output directory (bucket root)")
	fs.StringVar(&o.base, "base", "", "public base URL of the bucket (default "+DefaultBaseURL+")")
	fs.StringVar(&o.repo, "repo", "https://github.com/hostatlas-app/smartdisk", "repository URL")
	fs.StringVar(&o.scripts, "scripts", "scripts", "directory holding install.sh")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if o.base == "" {
		o.base = DefaultBaseURL
	}
	_, err := layout(o)
	return err
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "releaselayout:", err)
		os.Exit(1)
	}
}
