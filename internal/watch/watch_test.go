// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

package watch

import (
	"reflect"
	"testing"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/health"
)

func ptr[T any](v T) *T { return &v }

func TestTemperatureLimit(t *testing.T) {
	for _, c := range []struct {
		name  string
		r     api.Report
		limit int
	}{
		{"unknown kind", api.Report{}, 70},
		{"hard disk by kind", api.Report{Disk: api.Disk{Kind: "hdd"}}, 55},
		{"spinning by rpm", api.Report{Drive: &api.Drive{RotationRPM: ptr(7200)}}, 55},
		{"rpm 0 beats kind", api.Report{Disk: api.Disk{Kind: "hdd"}, Drive: &api.Drive{RotationRPM: ptr(0)}}, 70},
		{"lower rating wins", api.Report{Values: api.Values{RatedMaxTempC: ptr(int64(65))}}, 65},
		{"higher rating ignored", api.Report{Values: api.Values{RatedMaxTempC: ptr(int64(85))}}, 70},
		{"zero rating ignored", api.Report{Values: api.Values{RatedMaxTempC: ptr(int64(0))}}, 70},
	} {
		if got := TemperatureLimit(c.r); got != c.limit {
			t.Errorf("%s: %d, want %d", c.name, got, c.limit)
		}
	}
}

func TestCompare(t *testing.T) {
	r := api.Report{Values: api.Values{TemperatureC: ptr(40), Pending: ptr(int64(0)), CRCErrors: ptr(int64(3))}}
	old := Take(r, health.Good)
	if old.Hot() || old.LimitC != 70 || *old.Counts[Pending] != 0 || old.Counts[Reallocated] != nil {
		t.Fatalf("snapshot %+v", old)
	}
	if got := Compare(old, old); got != nil {
		t.Errorf("unchanged: %q", got)
	}
	r.Values.TemperatureC, r.Values.Pending, r.Values.CRCErrors = ptr(71), ptr(int64(8)), ptr(int64(2))
	r.Values.Reallocated = ptr(int64(5)) // new, without an earlier value: not a change
	worse := Take(r, health.Caution)
	want := []string{"health GOOD → CAUTION", "sectors waiting for reallocation 0 → 8", "temperature 71 °C (limit 70 °C)"}
	if got := Compare(old, worse); !reflect.DeepEqual(got, want) {
		t.Errorf("worse: %q", got)
	}
	// Better, still hot, or from UNKNOWN: nothing to report.
	r.Values.TemperatureC, r.Values.Pending = ptr(40), ptr(int64(0))
	if got := Compare(worse, Take(r, health.Good)); got != nil {
		t.Errorf("better: %q", got)
	}
	if got := Compare(worse, worse); got != nil {
		t.Errorf("still hot: %q", got)
	}
	if got := Compare(Snapshot{Level: health.Unknown}, Snapshot{Level: health.Bad}); got != nil {
		t.Errorf("from unknown: %q", got)
	}
	names := []string{}
	for _, c := range Counters {
		names = append(names, c.String())
	}
	if names[4] != "media errors" || names[3] != "transfer errors" {
		t.Errorf("names %q", names)
	}
}
