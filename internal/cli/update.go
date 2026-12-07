// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/term"
	"github.com/hostatlas-app/smartdisk/internal/update"
)

func (a *App) currentExecutable() (string, error) {
	exe, err := a.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// appBundle is the SmartDisk.app this binary belongs to, "" if none. The
// app carries the engine in Contents/Helpers and updates it together with
// itself (Sparkle); /usr/local/bin/smartdisk may be a link to that copy
// ("Install Command Line Tool" in the app).
func (a *App) appBundle() string {
	exe, err := a.currentExecutable()
	if err != nil {
		return ""
	}
	helpers := filepath.Dir(exe)
	contents := filepath.Dir(helpers)
	app := filepath.Dir(contents)
	if filepath.Base(helpers) != "Helpers" || filepath.Base(contents) != "Contents" || !strings.HasSuffix(app, ".app") {
		return ""
	}
	return app
}

// homebrew reports whether this binary was installed by Homebrew (it lives
// in the Cellar); Homebrew must do its updates, or it loses track of them.
func (a *App) homebrew() bool {
	exe, err := a.currentExecutable()
	return err == nil && strings.Contains(filepath.ToSlash(exe), "/Cellar/smartdisk/")
}

// statePath is the update-check cache; never written as root, so no
// root-owned files end up in the user's cache.
func (a *App) statePath() string {
	if a.root() {
		return ""
	}
	return a.UpdateStatePath
}

func (a *App) cmdUpdate(ctx context.Context, args []string) int {
	fs := a.newFlags("update", "Usage: smartdisk update [-check] [-force]")
	check := fs.Bool("check", false, "only check whether a newer version exists")
	force := fs.Bool("force", false, "reinstall even if this version is current (also for development builds)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// Replacing the app's copy would break its signature, and the app would
	// put its own version back with the next update.
	if app := a.appBundle(); app != "" {
		a.printf("This smartdisk is part of %s and is updated together with the app.\n", app)
		a.println("Open SmartDisk and choose SmartDisk → Check for Updates…")
		return 0
	}
	brew := a.homebrew()
	m, err := a.Update.Latest(ctx)
	if err != nil {
		a.errorln("Error: cannot read the latest release:", err)
		return 1
	}
	update.SaveState(a.statePath(), update.State{CheckedAt: a.Now(), Latest: m.Version})

	released := update.IsRelease(a.Version)
	newer := !released || update.Compare(m.Version, a.Version) > 0
	p := a.out()
	p.Row("Installed", a.VersionString())
	p.Row("Latest", fmt.Sprintf("%s (released %s)", m.Version, m.ReleasedAt.Format("2006-01-02")))
	switch {
	case !released && !*force:
		a.println("\nThis is a development build – use `smartdisk update -force` to install the latest release.")
		return 0
	case !newer && !*force:
		a.println("\n" + a.paint(term.Green, "smartdisk is up to date."))
		return 0
	case brew:
		msg := "smartdisk was installed with Homebrew – update it with `brew upgrade smartdisk`."
		if newer {
			msg = "A newer version is available – smartdisk was installed with Homebrew: run `brew upgrade smartdisk`."
		}
		a.println("\n" + a.paint(term.Yellow, msg))
		return 0
	case *check:
		a.println("\n" + a.paint(term.Yellow, "A newer version is available – run `smartdisk update`."))
		return 0
	}

	target, err := a.currentExecutable()
	if err != nil {
		return a.fail(err)
	}
	a.printf("\nDownloading %s for %s/%s …\n", m.Version, a.GOOS, a.GOARCH)
	bin, err := a.Update.Download(ctx, m)
	if err == nil {
		err = a.Update.CheckVersion(ctx, bin, m.Version)
	}
	if err != nil {
		a.errorln(a.paint(term.Red, "Error: "+err.Error()))
		return 1
	}
	a.println(a.paint(term.Dim, "  origin, signature, checksum and version verified"))
	err = update.Replace(target, bin, func(tmp, target string) error {
		a.printf("%s is not writable – using sudo (it may ask for your password)…\n", filepath.Dir(target))
		return a.Run("sudo", "install", "-m", "755", tmp, target)
	})
	if err != nil {
		a.errorln(a.paint(term.Red, "Error replacing "+target+": "+err.Error()))
		return 1
	}
	out, _ := a.Output(target, "--version")
	a.printf("%s %s\n", a.paint(term.Green, "Updated:"), strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0])
	return 0
}

// updateHint prints a one-line hint when a newer release exists. It never
// runs for development builds, under sudo, outside a terminal or when
// SMARTDISK_NO_UPDATE_CHECK is set.
func (a *App) updateHint(ctx context.Context) {
	if !update.IsRelease(a.Version) || a.root() || !a.StderrTTY || a.Getenv("SMARTDISK_NO_UPDATE_CHECK") != "" || a.appBundle() != "" {
		return
	}
	if latest := a.Update.Hint(ctx, a.Version, a.statePath(), a.Now(), 24*time.Hour); latest != "" {
		how := "smartdisk update"
		if a.homebrew() {
			how = "brew upgrade smartdisk"
		}
		a.errorln(a.paint(term.Yellow, fmt.Sprintf("smartdisk %s is available (you have %s) – run `%s`", latest, a.Version, how)))
	}
}
