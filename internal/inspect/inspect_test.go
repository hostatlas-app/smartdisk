// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"strings"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/health"
	"github.com/hostatlas-app/smartdisk/internal/readtest"
)

func ptr[T any](v T) *T { return &v }

// good is a healthy drive with every check run.
func good() Input {
	return Input{
		HasSMART: true,
		Health:   health.Result{Level: health.Good, LifePercent: -1},
		Hours:    ptr(int64(1200)),
		SelfTest: SelfTest{Passed: ptr(true), Status: "Completed without error"},
		ReadTest: &readtest.Result{Level: health.Good, BytesRead: 24 << 30, Verdict: "no problems"},
	}
}

func check(t *testing.T, r Result, name string) Check {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check %q in %+v", name, r.Checks)
	return Check{}
}

func TestEvaluate(t *testing.T) {
	cases := []struct {
		name   string
		change func(*Input)
		advice Advice
		check  string
		status Status
		text   string
	}{
		{"healthy", func(*Input) {}, Recommended, "Surface", OK, "25.8 GB read without errors"},
		{"healthy history", func(*Input) {}, Recommended, "History", OK, "no earlier reports"},
		{"healthy hours", func(*Input) {}, Recommended, "Wear", OK, "1,200 h powered on"},
		{"smart bad", func(in *Input) {
			in.Health = health.Result{Level: health.Bad, Reasons: []string{"12 pending sectors"}, LifePercent: -1}
		}, Avoid, "Health", Bad, "12 pending sectors"},
		{"smart bad without reason", func(in *Input) {
			in.Health = health.Result{Level: health.Bad, LifePercent: -1}
		}, Avoid, "Health", Bad, "SMART rates the drive BAD"},
		{"smart caution", func(in *Input) {
			in.Health = health.Result{Level: health.Caution, Reasons: []string{"8 reallocated sectors"}, LifePercent: -1}
		}, Caution, "Health", Warn, "8 reallocated sectors"},
		{"smart no rating", func(in *Input) {
			in.Health = health.Result{Level: health.Unknown, LifePercent: -1}
		}, Recommended, "Health", Skipped, "no rating"},
		{"no smart", func(in *Input) { in.HasSMART = false }, Unknown, "Health", Skipped, "could not be read"},
		{"no smart but bad surface", func(in *Input) {
			in.HasSMART = false
			in.ReadTest = &readtest.Result{Level: health.Bad, Verdict: "3 read errors"}
		}, Avoid, "Surface", Bad, "3 read errors"},
		{"reset smart", func(in *Input) {
			in.Tampered = "SMART shows 10 h, but the device statistics show 30,000 h"
			in.Health = health.Result{Level: health.Caution, Reasons: []string{in.Tampered}, LifePercent: -1}
		}, Avoid, "Tampering", Bad, "30,000 h"},
		{"reset smart health text", func(in *Input) {
			in.Tampered = "reset"
			in.Health = health.Result{Level: health.Caution, Reasons: []string{"reset", "5 pending"}, LifePercent: -1}
		}, Avoid, "Health", Warn, "5 pending"},
		{"reset smart only reason", func(in *Input) {
			in.Tampered = "reset"
			in.Health = health.Result{Level: health.Caution, Reasons: []string{"reset"}, LifePercent: -1}
		}, Avoid, "Health", Warn, "SMART rates the drive CAUTION"},
		{"hours lower than in the cloud", func(in *Input) {
			in.Cloud = []Earlier{{ID: "HA-1", PowerOnHours: ptr(int64(900))}, {ID: "HA-2", PowerOnHours: ptr(int64(40000))}}
		}, Avoid, "Tampering", Bad, "HA-2"},
		{"no tampering", func(*Input) {}, Recommended, "Tampering", OK, "no sign"},
		{"self-test failed", func(in *Input) {
			in.SelfTest = SelfTest{Passed: ptr(false), Status: "Completed: read failure"}
		}, Avoid, "Self-test", Bad, "read failure"},
		{"self-test no verdict", func(in *Input) {
			in.SelfTest = SelfTest{Status: "no self-test result in the log"}
		}, Caution, "Self-test", Warn, "no verdict"},
		{"self-test skipped", func(in *Input) {
			in.SelfTest = SelfTest{Skipped: "NVMe"}
		}, Recommended, "Self-test", Skipped, "NVMe"},
		{"surface caution", func(in *Input) {
			in.ReadTest = &readtest.Result{Level: health.Caution, Verdict: "2 slow reads"}
		}, Caution, "Surface", Warn, "2 slow reads"},
		{"surface skipped", func(in *Input) {
			in.ReadTest, in.ReadSkip = nil, "no Full Disk Access"
		}, Recommended, "Surface", Skipped, "Full Disk Access"},
		{"surface stopped", func(in *Input) {
			in.ReadTest = &readtest.Result{Interrupted: true}
		}, Recommended, "Surface", Skipped, "stopped"},
		{"worn ssd", func(in *Input) { in.Health.LifePercent = 12 }, Caution, "Wear", Warn, "only 12 %"},
		{"old drive", func(in *Input) { in.Hours = ptr(int64(61000)) }, Caution, "Wear", Warn, "61,000 h"},
		{"cloud skipped", func(in *Input) { in.CloudSkip = "offline" }, Recommended, "History", Skipped, "offline"},
		{"cloud consistent", func(in *Input) {
			in.Cloud = []Earlier{{ID: "HA-1", PowerOnHours: ptr(int64(800))}}
		}, Recommended, "History", OK, "1 earlier report(s)"},
		{"cloud flagged", func(in *Input) {
			in.Cloud = []Earlier{{ID: "HA-1"}, {ID: "HA-2", Flags: []string{"firmware_changed"}}}
		}, Caution, "History", Warn, "2 earlier report(s) in the SmartDisk Cloud, 1 with"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			in := good()
			c.change(&in)
			r := Evaluate(in)
			if r.Advice != c.advice {
				t.Errorf("advice = %s, want %s (%+v)", r.Advice, c.advice, r.Checks)
			}
			got := check(t, r, c.check)
			if got.Status != c.status || !strings.Contains(got.Text, c.text) {
				t.Errorf("%s = %s %q, want %s containing %q", c.check, got.Status, got.Text, c.status, c.text)
			}
		})
	}
}

func TestEvaluateWithoutSMART(t *testing.T) {
	r := Evaluate(Input{SelfTest: SelfTest{Skipped: "no SMART"}, ReadSkip: "skipped", CloudSkip: "no serial"})
	for _, c := range r.Checks {
		if c.Name == "Tampering" || c.Name == "Wear" {
			t.Errorf("unexpected check without SMART: %+v", c)
		}
	}
	if len(r.Checks) != 4 || r.Advice != Unknown {
		t.Errorf("got %s %+v", r.Advice, r.Checks)
	}
}

func TestEvaluateNoHours(t *testing.T) {
	in := good()
	in.Hours = nil
	in.Cloud = []Earlier{{ID: "HA-1", PowerOnHours: ptr(int64(5))}}
	r := Evaluate(in)
	for _, c := range r.Checks {
		if c.Name == "Wear" {
			t.Errorf("wear without hours or life: %+v", c)
		}
	}
	if check(t, r, "Tampering").Status != OK {
		t.Errorf("tampering without hours: %+v", r.Checks)
	}
}

func TestAdviceText(t *testing.T) {
	for a, want := range map[Advice]string{
		Recommended: "Recommended", Caution: "Caution", Avoid: "Avoid", Unknown: "Unknown",
	} {
		if !strings.HasPrefix(a.Text(), want+" –") {
			t.Errorf("%s: %q", a, a.Text())
		}
	}
}
