// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// State is the cached result of the last update check.
type State struct {
	CheckedAt time.Time `json:"checked_at"`
	Latest    string    `json:"latest"`
}

// StatePath is the cache file of the daily check ("" if there is no cache dir).
func StatePath() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "smartdisk", "update-check.json")
}

// LoadState reads the cached state (zero State if absent or unreadable).
func LoadState(path string) State {
	var s State
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

// SaveState writes the cached state; errors are ignored (it is only a cache).
func SaveState(path string, s State) {
	if path == "" {
		return
	}
	b, _ := json.Marshal(s)
	if os.MkdirAll(filepath.Dir(path), 0o700) == nil {
		_ = os.WriteFile(path, b, 0o600)
	}
}

// Hint returns the newer version to mention, or "". The release bucket is
// asked at most once per checkEvery (with a short timeout); in between the
// cached answer is used. A failed check is cached too, so offline machines
// are not slowed down on every run.
func (up *Updater) Hint(ctx context.Context, current, statePath string, now time.Time, checkEvery time.Duration) string {
	if !IsRelease(current) || statePath == "" {
		return ""
	}
	st := LoadState(statePath)
	if now.Sub(st.CheckedAt) > checkEvery {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if m, err := up.Latest(ctx); err == nil {
			st.Latest = m.Version
		}
		st.CheckedAt = now
		SaveState(statePath, st)
	}
	if st.Latest != "" && Compare(st.Latest, current) > 0 {
		return st.Latest
	}
	return ""
}
