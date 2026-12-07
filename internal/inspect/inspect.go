// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package inspect turns the checks of a used drive – SMART, tampering, the
// drive's self-test, a surface read test and its history in the cloud – into
// one piece of advice: recommended, caution or avoid, with the reasons.
//
// It only weighs results; reading the drive is the caller's job.
package inspect

import (
	"fmt"

	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/readtest"
	"github.com/hostatlas-app/smartdisk/internal/term"
)

// Status of one check.
type Status string

const (
	OK      Status = "ok"
	Warn    Status = "warn"
	Bad     Status = "bad"
	Skipped Status = "skipped"
)

// Check is one line of the result.
type Check struct {
	Name   string
	Status Status
	Text   string
}

// Advice is the outcome.
type Advice string

const (
	Recommended Advice = "recommended"
	Caution     Advice = "caution"
	Avoid       Advice = "avoid"
	Unknown     Advice = "unknown" // SMART could not be read
)

// SelfTest is how the drive's own short test went.
type SelfTest struct {
	Skipped string // why it did not run, "" if it ran
	Passed  *bool  // nil: no verdict in the log
	Status  string // the log's status text
}

// Hours of one earlier cloud report.
type Earlier struct {
	ID           string
	PowerOnHours *int64
	Flags        []string
}

// Input is everything that was found out.
type Input struct {
	HasSMART  bool
	Health    health.Result
	Tampered  string // why the SMART values look reset, "" if they don't
	Hours     *int64 // power-on hours now
	SelfTest  SelfTest
	ReadTest  *readtest.Result // nil: not run
	ReadSkip  string           // why the read test did not run
	Cloud     []Earlier        // earlier reports of this drive, oldest first
	CloudSkip string           // why the cloud was not asked ("" when it was)
}

// Result is the advice with its checks.
type Result struct {
	Advice Advice
	Checks []Check
}

// HoursOld is when a drive counts as well used (about 5.7 years powered on).
const HoursOld = 50000

// LifeLow is the remaining SSD life that is worth a warning.
const LifeLow = 20

// Evaluate weighs the checks.
func Evaluate(in Input) Result {
	var r Result
	add := func(name string, s Status, format string, a ...any) {
		r.Checks = append(r.Checks, Check{name, s, fmt.Sprintf(format, a...)})
	}

	switch {
	case !in.HasSMART:
		add("Health", Skipped, "SMART could not be read – the drive's condition is unknown")
	case in.Health.Level == health.Bad:
		add("Health", Bad, "%s", reason(in.Health, in.Tampered, "SMART rates the drive BAD"))
	case in.Health.Level == health.Caution:
		add("Health", Warn, "%s", reason(in.Health, in.Tampered, "SMART rates the drive CAUTION"))
	case in.Health.Level == health.Unknown:
		add("Health", Skipped, "SMART gives no rating for this drive")
	default:
		add("Health", OK, "SMART rates the drive GOOD")
	}

	tampered := in.Tampered
	if tampered == "" && in.Hours != nil {
		for _, e := range in.Cloud {
			if e.PowerOnHours != nil && *e.PowerOnHours > *in.Hours {
				tampered = fmt.Sprintf("an earlier report (%s) shows %s h – more than the %s h now: SMART was probably reset",
					e.ID, term.Thousands(*e.PowerOnHours), term.Thousands(*in.Hours))
				break
			}
		}
	}
	switch {
	case tampered != "":
		add("Tampering", Bad, "%s", tampered)
	case in.HasSMART:
		add("Tampering", OK, "no sign of reset SMART values")
	}

	switch {
	case in.SelfTest.Skipped != "":
		add("Self-test", Skipped, "%s", in.SelfTest.Skipped)
	case in.SelfTest.Passed != nil && *in.SelfTest.Passed:
		add("Self-test", OK, "the drive's short self-test passed")
	case in.SelfTest.Passed != nil:
		add("Self-test", Bad, "the drive's short self-test failed: %s", in.SelfTest.Status)
	default:
		add("Self-test", Warn, "the self-test gave no verdict: %s", in.SelfTest.Status)
	}

	switch rt := in.ReadTest; {
	case rt == nil:
		add("Surface", Skipped, "%s", in.ReadSkip)
	case rt.Interrupted:
		add("Surface", Skipped, "the read test was stopped")
	case rt.Level == health.Bad:
		add("Surface", Bad, "%s", rt.Verdict)
	case rt.Level == health.Caution:
		add("Surface", Warn, "%s", rt.Verdict)
	default:
		add("Surface", OK, "%s read without errors", term.Bytes(float64(rt.BytesRead)))
	}

	if in.HasSMART {
		switch {
		case in.Health.LifePercent >= 0 && in.Health.LifePercent < LifeLow:
			add("Wear", Warn, "only %d %% of the SSD's rated life left", in.Health.LifePercent)
		case in.Hours != nil && *in.Hours >= HoursOld:
			add("Wear", Warn, "%s h powered on – a well-used drive", term.Thousands(*in.Hours))
		case in.Hours != nil:
			add("Wear", OK, "%s h powered on", term.Thousands(*in.Hours))
		}
	}

	switch {
	case in.CloudSkip != "":
		add("History", Skipped, "%s", in.CloudSkip)
	case len(in.Cloud) == 0:
		add("History", OK, "no earlier reports in the SmartDisk Cloud")
	default:
		flagged := 0
		for _, e := range in.Cloud {
			if len(e.Flags) > 0 {
				flagged++
			}
		}
		if flagged > 0 {
			add("History", Warn, "%d earlier report(s) in the SmartDisk Cloud, %d with values that went backwards", len(in.Cloud), flagged)
		} else {
			add("History", OK, "%d earlier report(s) in the SmartDisk Cloud, consistent", len(in.Cloud))
		}
	}

	r.Advice = Recommended
	for _, c := range r.Checks {
		switch c.Status {
		case Bad:
			r.Advice = Avoid
		case Warn:
			if r.Advice == Recommended {
				r.Advice = Caution
			}
		}
	}
	if !in.HasSMART && r.Advice == Recommended {
		r.Advice = Unknown
	}
	return r
}

// reason is the first reason for the rating that the tampering check does
// not already show.
func reason(h health.Result, tampered, fallback string) string {
	for _, r := range h.Reasons {
		if r != tampered {
			return r
		}
	}
	return fallback
}

// Text is the advice in a sentence.
func (a Advice) Text() string {
	switch a {
	case Recommended:
		return "Recommended – nothing speaks against this drive."
	case Caution:
		return "Caution – the drive works, but something is worth a closer look or a lower price."
	case Avoid:
		return "Avoid – the drive is failing or its history was tampered with."
	}
	return "Unknown – SMART could not be read, so the drive's condition cannot be judged."
}
