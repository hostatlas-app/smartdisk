// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/rescue"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

// rescueJob is a prepared rescue: the disk, the open image and its map.
type rescueJob struct {
	disk     *disk.Disk
	image    string
	mapPath  string
	img      *os.File
	m        *rescue.Map
	resumed  bool
	uid, gid int // owner of image and map; -1 = keep
	version  string
}

// MapSuffix is appended to the image path for the mapfile.
const MapSuffix = ".map"

// prepareRescue checks the destination and opens (or continues) the image.
// owner is a user ID ("501") or "" for the sudo user, if any.
func (a *App) prepareRescue(ctx context.Context, d *disk.Disk, path, owner string) (*rescueJob, error) {
	if path == "" {
		return nil, errors.New("an image file is needed")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return nil, fmt.Errorf("the folder for the image does not exist: %w", err)
	}
	j := &rescueJob{disk: d, image: filepath.Join(dir, filepath.Base(abs)), uid: -1, gid: -1, version: a.Version}
	j.mapPath = j.image + MapSuffix
	if j.uid, j.gid, err = a.rescueOwner(owner); err != nil {
		return nil, err
	}

	loc, err := a.Sys.Location(ctx, dir)
	if err != nil {
		return nil, err
	}
	if slices.Contains(loc.Disks, d.ID) {
		return nil, fmt.Errorf("%s is on %s itself – the image must go to another disk", dir, d.ID)
	}

	imgInfo, imgErr := os.Lstat(j.image)
	_, mapErr := os.Lstat(j.mapPath)
	switch {
	case imgErr == nil && mapErr == nil: // continue
		if !imgInfo.Mode().IsRegular() || imgInfo.Size() != d.Size {
			return nil, fmt.Errorf("%s is not an image of %s (%s)", j.image, d.ID, term.Bytes(float64(d.Size)))
		}
		if j.img, err = openOwnFile(j.image, os.O_RDWR, 0); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(j.mapPath, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err == nil {
			j.m, err = rescue.ReadMap(f, d.Size)
			_ = f.Close()
		}
		if err != nil {
			_ = j.img.Close()
			return nil, fmt.Errorf("reading %s: %w", j.mapPath, err)
		}
		j.resumed = true
	case imgErr == nil:
		return nil, fmt.Errorf("%s already exists – choose a new name, or delete it to start over", j.image)
	case mapErr == nil:
		return nil, fmt.Errorf("the map %s exists, but its image %s is missing", j.mapPath, j.image)
	case !errors.Is(imgErr, fs.ErrNotExist):
		return nil, imgErr
	default: // a new rescue; the image holds everything on the disk, so only its owner may read it
		if loc.Free < d.Size {
			return nil, fmt.Errorf("not enough free space for the image: it needs %s, %s is free",
				term.Bytes(float64(d.Size)), term.Bytes(float64(loc.Free)))
		}
		if j.img, err = openOwnFile(j.image, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
			return nil, err
		}
		j.m = rescue.NewMap(d.Size)
		if err = j.img.Truncate(d.Size); err == nil {
			err = j.chown(j.img)
		}
		if err == nil {
			err = j.save(j.m) // so the rescue can be continued from the first moment
		}
		if err != nil {
			_ = j.img.Close()
			_ = os.Remove(j.image)
			_ = os.Remove(j.mapPath)
			return nil, err
		}
	}
	return j, nil
}

// rescueOwner: -owner (the app's helper passes the user it runs for), else
// the user who ran sudo, else nobody (the files stay root's).
func (a *App) rescueOwner(owner string) (uid, gid int, err error) {
	if owner == "" {
		owner = a.Getenv("SUDO_UID")
		if owner == "" || !a.root() {
			return -1, -1, nil
		}
	}
	uid, err = strconv.Atoi(owner)
	if err != nil || uid < 0 {
		return -1, -1, fmt.Errorf("invalid owner %q", owner)
	}
	if g := a.Getenv("SUDO_GID"); g != "" && owner == a.Getenv("SUDO_UID") {
		if gid, err = strconv.Atoi(g); err == nil {
			return uid, gid, nil
		}
	}
	u, err := user.LookupId(owner)
	if err != nil {
		return -1, -1, fmt.Errorf("unknown owner %s: %w", owner, err)
	}
	gid, err = strconv.Atoi(u.Gid)
	if err != nil {
		return -1, -1, fmt.Errorf("unknown group of owner %s", owner)
	}
	return uid, gid, nil
}

// openOwnFile opens a file the rescue writes to – as root, in a folder of
// the user. It must be a regular file with no other name: a symbolic link
// is not followed, and a hard link to a file elsewhere (which the user may
// not write) is refused, so the rescue never writes anywhere else.
func openOwnFile(path string, flag int, perm os.FileMode) (*os.File, error) {
	f, err := os.OpenFile(path, flag|syscall.O_NOFOLLOW, perm)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err == nil {
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !fi.Mode().IsRegular() || !ok || st.Nlink != 1 {
			err = fmt.Errorf("%s is not a plain file (it is a link or special file)", path)
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// chown gives a file to the user, through the open file (never by path,
// which could be swapped in the meantime).
func (j *rescueJob) chown(f *os.File) error {
	if j.uid < 0 {
		return nil
	}
	return f.Chown(j.uid, j.gid)
}

// save writes the map next to the image: the image's data first (so the
// map never claims more than is on disk), then a new map that replaces
// the old one in a single step.
func (j *rescueJob) save(m *rescue.Map) error {
	if err := j.img.Sync(); err != nil {
		return fmt.Errorf("saving the image: %w", err)
	}
	// Always a new file: whatever has this name (a leftover, or a link
	// someone placed there) is removed, never written through.
	tmp := j.mapPath + ".tmp"
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("saving the map: %w", err)
	}
	f, err := openOwnFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("saving the map: %w", err)
	}
	err = m.Write(f, j.version)
	if err == nil {
		err = j.chown(f)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, j.mapPath)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("saving the map: %w", err)
	}
	return nil
}

// runRescue takes the disk from macOS, rescues it and hands it back.
func (a *App) runRescue(ctx context.Context, j *rescueJob, retries int, step func(string), progress func(rescue.Event)) (*rescue.Result, error) {
	defer j.img.Close()
	if err := a.refuseOwnDisk(ctx, j.disk); err != nil {
		return nil, err
	}
	vols := a.Sys.Volumes()
	step(fmt.Sprintf("Unmounting %s …", j.disk.ID))
	if err := vols.Unmount(j.disk.ID); err != nil {
		return nil, fmt.Errorf("%s could not be unmounted – quit the apps that use it and try again (%w)", j.disk.ID, err)
	}
	defer func() {
		step(fmt.Sprintf("Mounting %s again …", j.disk.ID))
		_ = vols.Mount(j.disk.ID) // a disk without readable volumes stays unmounted
	}()
	src, err := a.Sys.OpenRaw(j.disk)
	if err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) {
			err = fmt.Errorf("%w – macOS needs Full Disk Access for raw access to this disk", err)
		}
		return nil, err
	}
	defer src.Close()
	step(fmt.Sprintf("Reading %s …", j.disk.ID))
	cfg := rescue.Config{BlockSize: j.disk.BlockSize, Retries: retries}
	return rescue.Run(ctx, src, j.img, j.m, cfg, a.Now, j.save, progress)
}

func rescueExit(res *rescue.Result) int {
	switch {
	case res.Interrupted:
		return 130
	case res.Bad > 0:
		return 3
	}
	return 0
}

func bytesText(n int64) string { return term.Bytes(float64(n)) }

const rescueUsage = "Usage: sudo smartdisk rescue <disk> <image file> [-retries N]"

func (a *App) cmdRescue(ctx context.Context, args []string) int {
	fs := a.newFlags("rescue", rescueUsage)
	retries := fs.Int("retries", 1, "extra passes over the unreadable sectors")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return 2
	}
	if len(pos) != 2 || *retries < 0 || *retries > 100 {
		fs.Usage()
		return 2
	}
	if a.needRoot("The rescue needs root privileges for raw device access", "rescue "+pos[0]+" "+pos[1]) {
		return 1
	}
	d, err := a.Sys.GetDisk(ctx, pos[0])
	if err != nil {
		return a.fail(err)
	}
	j, err := a.prepareRescue(ctx, d, pos[1], "")
	if err != nil {
		return a.fail(err)
	}

	p := a.out()
	p.Header(fmt.Sprintf("Rescue %s · %s · %s", d.ID, d.Model, term.Bytes(float64(d.Size))))
	a.println(a.paint(term.Dim, "  Only reads "+d.ID+". Readable data goes to the image, unreadable sectors stay zeros."))
	a.println(a.paint(term.Dim, "  Press Ctrl-C to stop – the same command continues later."))
	if j.resumed {
		a.println(a.paint(term.Dim, fmt.Sprintf("  Continuing: %s of %s rescued so far.",
			bytesText(j.m.Total(rescue.Done)), bytesText(d.Size))))
	}
	a.println()

	pr := &progress{a: a}
	res, err := a.runRescue(ctx, j, *retries, func(s string) { pr.clear(); a.logf("%s", s) }, func(e rescue.Event) {
		eta := ""
		if e.ETA > 0 {
			eta = "  remaining ≈ " + elapsed(e.ETA)
		}
		pr.show(false, "  %-8s %5.1f %%  %s  unreadable: %s%s", e.Phase, settled(e), term.MBps(e.Rate), bytesText(e.Bad), eta)
	})
	pr.clear()
	if err != nil {
		if res == nil {
			return a.fail(err)
		}
		a.errorln("Error:", err)
	}
	level, verdict := res.Verdict(bytesText)
	if res.Interrupted {
		a.println(a.paint(term.Yellow, "  Stopped – run the same command again to continue."))
	}
	p.Row("Rescued", fmt.Sprintf("%s of %s (%.1f %%) in %s", bytesText(res.Rescued), bytesText(res.Size),
		float64(res.Rescued)*100/float64(res.Size), term.Duration(res.Elapsed)))
	p.Row("Unreadable", bytesText(res.Bad))
	for i, b := range res.BadAreas {
		if i == 10 {
			p.Continue(fmt.Sprintf("… and %d more areas", len(res.BadAreas)-10))
			break
		}
		p.Continue(a.paint(term.Red, fmt.Sprintf("at %s (byte %s): %s", bytesText(b.Pos), term.Thousands(b.Pos), bytesText(b.Size))))
	}
	p.Row("Image", j.image)
	p.Row("Map", j.mapPath)
	p.Row("Result", a.paint(term.Bold+report.LevelCode(level), "● "+level.String())+"  "+verdict)
	a.println()
	if err != nil {
		return 1
	}
	return rescueExit(res)
}

// settled is the share of the disk that is either rescued or known bad.
func settled(e rescue.Event) float64 {
	return float64(e.Rescued+e.Bad) * 100 / float64(e.Total)
}

func (a *App) jsonRescue(ctx context.Context, args []string) int {
	s := api.NewStream(a.Stdout)
	fs := a.jsonFlags("rescue")
	retries := fs.Int("retries", 1, "extra passes over the unreadable sectors")
	owner := fs.String("owner", "", "user ID that owns the image and the map")
	pos, err := parseInterspersed(fs, args)
	if err != nil || len(pos) != 2 || *retries < 0 || *retries > 100 {
		return a.streamFail(s, errors.New("usage: smartdisk rescue --json <disk> <image file> [-retries N] [-owner UID]"), 2)
	}
	d, code := a.streamDisk(s, pos[:1], "rescue")
	if d == nil {
		return code
	}
	if !a.root() {
		return a.streamFail(s, errors.New("the rescue needs administrator rights for raw device access"), 1)
	}
	j, err := a.prepareRescue(ctx, d, pos[1], *owner)
	if err != nil {
		return a.streamFail(s, err, 1)
	}
	var last time.Time
	var lastPhase rescue.Phase = -1
	res, err := a.runRescue(ctx, j, *retries, func(msg string) { s.Emit(api.Event{Type: "step", Message: msg}) },
		func(e rescue.Event) {
			// A new pass is always reported, the rest at most every ProgressInterval.
			if now := a.Now(); e.Phase != lastPhase || now.Sub(last) >= ProgressInterval {
				last, lastPhase = now, e.Phase
				s.Emit(api.Event{Type: "progress", Phase: e.Phase.String(), Done: e.Rescued, Total: e.Total,
					Percent: settled(e), BytesPerSecond: e.Rate, ETASeconds: e.ETA.Seconds(),
					ReadErrors: e.Errors, BadBytes: e.Bad, Map: e.Map.Overview(api.MapCells), Position: e.Pos})
			}
		})
	if res == nil {
		return a.streamFail(s, err, 1)
	}
	level, verdict := res.Verdict(bytesText)
	s.Emit(api.Event{Type: "result", Rescue: api.NewRescue(res, j.image, j.mapPath, j.resumed, level, verdict)})
	if err != nil {
		return a.streamFail(s, err, 1)
	}
	return rescueExit(res)
}
