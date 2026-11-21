// Copyright (c) 2026 HostAtlas Technologies LLC. All rights reserved.

package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/cloud"
	"github.com/hostatlas-app/smartdisk/internal/disk"
	"github.com/hostatlas-app/smartdisk/internal/pdf"
	"github.com/hostatlas-app/smartdisk/internal/report"
	"github.com/hostatlas-app/smartdisk/internal/term"
	"github.com/hostatlas-app/smartdisk/internal/wipe"
)

const wipeUsage = "Usage: sudo smartdisk wipe <disk> [-confirm <disk>] [-important] [-verify sample|full] [-no-format] [-o certificate.pdf] [-save certificate.json]"

type wipeFlags struct {
	confirm, verify, out, save *string
	important, noFormat        *bool
}

func (a *App) wipeFlagSet(json bool) (*wipeFlags, func([]string) ([]string, error)) {
	fs := a.newFlags("wipe", wipeUsage)
	if json {
		fs = a.jsonFlags("wipe")
	}
	f := &wipeFlags{
		confirm:   fs.String("confirm", "", "the disk ID again, to confirm without a question"),
		verify:    fs.String("verify", "sample", "sample: read back the first and last MiB and 1000 random spots; full: everything"),
		out:       fs.String("o", "", "write the certificate as a PDF"),
		save:      fs.String("save", "", "save the certificate as a JSON file (for pdf -from and upload -from)"),
		important: fs.Bool("important", false, "erase it even though it starts a Mac or holds Time Machine backups"),
		noFormat:  fs.Bool("no-format", false, "leave the disk empty instead of formatting it as exFAT"),
	}
	return f, func(args []string) ([]string, error) { return parseInterspersed(fs, args) }
}

// identity names the drive for the certificate: SMART when the drive reports
// model and serial, else the USB serial number, else what macOS knows.
func (a *App) identity(ctx context.Context, d *disk.Disk) (model, serial, firmware, source string) {
	if s, err := a.Sys.ReadSMART(ctx, d); err == nil && s.HasSMART() && s.ModelName != "" && s.SerialNumber != "" {
		return s.ModelName, s.SerialNumber, s.FirmwareVersion, "SMART"
	}
	if d.USB != nil && d.USB.Serial != "" {
		name := strings.TrimSpace(d.USB.Vendor + " " + d.USB.Product)
		if name == "" {
			name = d.Model
		}
		return name, d.USB.Serial, "", "USB"
	}
	return d.Model, "", "", "OS"
}

// runWipe takes the disk from macOS, wipes and checks it and formats it.
func (a *App) runWipe(ctx context.Context, d *disk.Disk, full, format bool, step func(string),
	progress func(wipe.Event)) (res *wipe.Result, formatted string, formatErr, err error) {
	step(fmt.Sprintf("Unmounting %s …", d.ID))
	if err := a.Sys.Volumes().Unmount(d.ID); err != nil {
		return nil, "", nil, fmt.Errorf("%s could not be unmounted – quit the apps that use it and try again (%w)", d.ID, err)
	}
	dev, err := a.Sys.OpenRawWrite(d)
	if err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) {
			err = fmt.Errorf("%w – macOS needs Full Disk Access for raw access to this disk", err)
		}
		_ = a.Sys.Volumes().Mount(d.ID)
		return nil, "", nil, err
	}
	step(fmt.Sprintf("Overwriting %s …", d.ID))
	res, err = wipe.Run(ctx, dev, wipe.Config{Size: d.Size, Full: full}, a.Now, progress)
	_ = dev.Close()
	if res == nil || res.Interrupted || !format {
		return res, "", nil, err
	}
	step(fmt.Sprintf("Formatting %s as exFAT …", d.ID))
	spec := disk.FormatSpec{FS: disk.ExFAT, Name: "Untitled"}
	if ferr := a.Sys.Format(d.ID, spec); ferr != nil {
		return res, "", ferr, err
	}
	return res, fmt.Sprintf("%s “%s”", spec.FS.Label(), spec.Name), nil, err
}

func (a *App) certificate(d *disk.Disk, model, serial, firmware, source string, res *wipe.Result, formatted string) []byte {
	body, _ := cloud.BuildErasure(cloud.ErasureInput{Disk: d, Model: model, Serial: serial, Firmware: firmware,
		Identity: source, Result: res, Formatted: formatted,
		Client: cloud.ClientInfo{Version: a.Version, OS: a.Sys.Info().OS, Arch: a.GOARCH}})
	return body
}

// printErasure prints a certificate.
func printErasure(p report.Printer, e *cloud.Erasure) {
	p.Header("Erasure certificate · " + e.Disk.Model)
	serial := e.Disk.Serial
	if serial == "" {
		serial = "not reported"
	}
	p.Row("Drive", e.Disk.Model)
	p.Row("Serial number", fmt.Sprintf("%s  (from %s)", serial, e.Disk.Identity))
	p.Row("Capacity", fmt.Sprintf("%s  (%s bytes)", term.Bytes(float64(e.Disk.CapacityBytes)), term.Thousands(e.Disk.CapacityBytes)))
	media := map[string]string{cloud.MediaHDD: "hard disk", cloud.MediaSSD: "SSD", cloud.MediaFlash: "flash memory (stick or card)"}[e.Disk.Media]
	if media == "" {
		media = "unknown"
	}
	if e.Disk.Transport != "" {
		media += " · " + e.Disk.Transport
	}
	p.Row("Media", media)
	p.Row("Method", e.MethodText)
	p.Row("Overwritten", fmt.Sprintf("%s of %s", term.Bytes(float64(e.WrittenBytes)), term.Bytes(float64(e.Disk.CapacityBytes))))
	check := fmt.Sprintf("%d spots read back (first and last MiB, random spots from seed %d)", e.Verification.Spots, e.Verification.Seed)
	if e.Verification.Mode == "full" {
		check = "every sector read back"
	}
	p.Row("Check", check)
	p.Row("SHA-256 read back", p.Paint(term.Dim, e.Verification.SHA256))
	p.Row("Started", strings.Replace(strings.TrimSuffix(e.StartedAt, "Z"), "T", " ", 1)+" UTC")
	p.Row("Finished", strings.Replace(strings.TrimSuffix(e.FinishedAt, "Z"), "T", " ", 1)+" UTC")
	if e.Formatted != "" {
		p.Row("Afterwards", "formatted as "+e.Formatted)
	}
	code := map[string]string{"clean": term.Green, "problems": term.Red}[e.Result]
	if code == "" {
		code = term.Yellow
	}
	p.Row("Result", p.Paint(term.Bold+code, "● "+strings.ToUpper(e.Result))+"  "+e.ResultText())
	for i, n := range e.Notes {
		if i == 0 {
			p.Row("Notes", p.Paint(term.Dim, n))
		} else {
			p.Continue(p.Paint(term.Dim, n))
		}
	}
	p.Blank()
}

// erasurePDF renders a certificate; meta adds lines under the title.
func (a *App) erasurePDF(e *cloud.Erasure, meta ...string) []byte {
	var buf bytes.Buffer
	printErasure(report.Printer{W: &buf, Style: term.Style{Color: true}}, e)
	return pdf.Render(pdf.Document{
		Title: "Erasure Certificate",
		Meta: append([]string{"Documented by SmartDisk " + a.Version,
			"Generated " + a.Now().Format("2006-01-02 15:04 MST")}, meta...),
		Body: buf.String(), Footer: "smartdisk " + a.Version + " · " + Copyright,
		Author: "HostAtlas Technologies LLC", Creator: "smartdisk " + a.Version, Created: a.Now(),
	})
}

func wipeExit(res *wipe.Result) int {
	switch {
	case res.Interrupted:
		return 130
	case !res.Clean():
		return 3
	}
	return 0
}

func (a *App) cmdWipe(ctx context.Context, args []string) int {
	f, parse := a.wipeFlagSet(false)
	pos, err := parse(args)
	if err != nil {
		return 2
	}
	if len(pos) != 1 || (*f.verify != "sample" && *f.verify != "full") {
		a.errorln(wipeUsage)
		return 2
	}
	if a.needRoot("Erasing needs root privileges for raw device access", "wipe "+strings.Join(args, " ")) {
		return 1
	}
	d, err := a.Sys.GetDisk(ctx, pos[0])
	if err != nil {
		return a.fail(err)
	}
	p := a.out()
	p.Header(fmt.Sprintf("Erase %s · %s · %s", d.ID, d.Model, term.Bytes(float64(d.Size))))
	a.println("  SmartDisk overwrites every sector with zeros, reads it back to check, formats the disk")
	a.println("  as exFAT and writes an erasure certificate. " + a.paint(term.Bold, "Everything on "+d.ID+" is lost."))
	if cloud.MediaOf(d) != cloud.MediaHDD {
		a.println(a.paint(term.Dim, "  SSDs, sticks and cards keep spare cells overwriting cannot reach – the certificate says so."))
	}
	a.println()
	if *f.confirm == "" && a.Interactive {
		var ok bool
		if *f.confirm, *f.important, ok = a.askErase(ctx, d); !ok {
			return 0
		}
	}
	if err := a.checkErasable(ctx, d, *f.confirm, *f.important, "erasing destroys everything on"); err != nil {
		return a.fail(err)
	}
	model, serial, firmware, source := a.identity(ctx, d)
	pr := &progress{a: a}
	res, formatted, formatErr, err := a.runWipe(ctx, d, *f.verify == "full", !*f.noFormat,
		func(s string) { pr.clear(); a.logf("%s", s) },
		func(e wipe.Event) {
			eta := ""
			if e.ETA > 0 {
				eta = "  remaining ≈ " + elapsed(e.ETA)
			}
			pr.show(false, "  %-6s %5.1f %%  %s  problems: %d%s", e.Phase, float64(e.Done)*100/float64(e.Total), term.MBps(e.Rate), e.Problems, eta)
		})
	pr.clear()
	if res == nil {
		return a.fail(err)
	}
	if formatErr != nil {
		a.errorln(a.paint(term.Yellow, "Formatting failed – "+formatErr.Error()))
	}
	body := a.certificate(d, model, serial, firmware, source, res, formatted)
	e, _ := cloud.ParseErasure(body)
	a.println()
	printErasure(p, e)
	if *f.save != "" {
		if err := os.WriteFile(*f.save, body, 0o644); err != nil { //nolint:gosec // G306: a certificate meant to be shared
			return a.fail(err)
		}
		a.chownToSudoUser(*f.save)
		a.println(a.paint(term.Green, "Certificate saved: ") + *f.save)
	}
	if *f.out != "" {
		if err := os.WriteFile(*f.out, a.erasurePDF(e), 0o644); err != nil { //nolint:gosec // G306: as above
			return a.fail(err)
		}
		a.chownToSudoUser(*f.out)
		a.println(a.paint(term.Green, "PDF saved: ") + *f.out)
	}
	return wipeExit(res)
}

func (a *App) jsonWipe(ctx context.Context, args []string) int {
	s := api.NewStream(a.Stdout)
	f, parse := a.wipeFlagSet(true)
	pos, err := parse(args)
	if err != nil || len(pos) != 1 || (*f.verify != "sample" && *f.verify != "full") {
		return a.streamFail(s, errors.New("usage: smartdisk wipe --json <disk> -confirm <disk> [-important] [-verify sample|full] [-no-format]"), 2)
	}
	d, code := a.streamDisk(s, pos, "wipe")
	if d == nil {
		return code
	}
	if !a.root() {
		return a.streamFail(s, errors.New("erasing needs administrator rights for raw device access"), 1)
	}
	if err := a.checkErasable(ctx, d, *f.confirm, *f.important, "erasing destroys everything on"); err != nil {
		return a.streamFail(s, err, 1)
	}
	model, serial, firmware, source := a.identity(ctx, d)
	full := *f.verify == "full"
	at := a.Now().Add(-ProgressInterval)
	last := wipe.Phase(-1)
	res, formatted, formatErr, err := a.runWipe(ctx, d, full, !*f.noFormat,
		func(msg string) { s.Emit(api.Event{Type: "step", Message: msg}) },
		func(e wipe.Event) {
			if now := a.Now(); e.Phase != last || e.Done == e.Total || now.Sub(at) >= ProgressInterval {
				at, last = now, e.Phase
				// Writing is most of the time; a sampled check takes moments.
				share, base := 99.0, 0.0
				if full {
					share = 50
				}
				if e.Phase == wipe.PhaseVerify {
					base, share = share, 100-share
				}
				s.Emit(api.Event{Type: "progress", Phase: e.Phase.String(), Done: e.Done, Total: e.Total,
					Percent: base + share*float64(e.Done)/float64(e.Total), BytesPerSecond: e.Rate,
					ETASeconds: e.ETA.Seconds(), Unrepaired: e.Problems, Map: string(e.Cells)})
			}
		})
	if res == nil {
		return a.streamFail(s, err, 1)
	}
	body := a.certificate(d, model, serial, firmware, source, res, formatted)
	e, _ := cloud.ParseErasure(body)
	w := &api.Wipe{Certificate: string(body), Result: e.Result, ResultText: e.ResultText(), Formatted: formatted != "",
		Map: string(res.Map), Media: e.Disk.Media}
	if formatErr != nil {
		w.FormatError = formatErr.Error()
	}
	s.Emit(api.Event{Type: "result", Wipe: w})
	return wipeExit(res)
}
