// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

// Package watch tells what got worse between two readings of a drive: a
// lower health rating, new damaged sectors or errors, or a temperature
// reaching the limit. Improvements are not news.
package watch

import (
	"fmt"

	"github.com/hostatlas-app/smartdisk/internal/api"
	"github.com/hostatlas-app/smartdisk/internal/health"
)

// Counter is a figure that only grows when something goes wrong.
type Counter int

const (
	Reallocated Counter = iota
	Pending
	Uncorrectable
	CRCErrors
	MediaErrors
	numCounters
)

// Counters lists every Counter in report order.
var Counters = []Counter{Reallocated, Pending, Uncorrectable, CRCErrors, MediaErrors}

func (c Counter) String() string {
	return [...]string{"reallocated sectors", "sectors waiting for reallocation",
		"uncorrectable sectors", "transfer errors", "media errors"}[c]
}

func (c Counter) value(v api.Values) *int64 {
	return [...]*int64{v.Reallocated, v.Pending, v.Uncorrectable, v.CRCErrors, v.MediaErrors}[c]
}

// Snapshot is what a reading says about a drive.
type Snapshot struct {
	Level        health.Level
	TemperatureC *int
	LimitC       int
	Counts       [numCounters]*int64
}

// Take reads a snapshot from a report rated level.
func Take(r api.Report, level health.Level) Snapshot {
	s := Snapshot{Level: level, TemperatureC: r.Values.TemperatureC, LimitC: TemperatureLimit(r)}
	for _, c := range Counters {
		s.Counts[c] = c.value(r.Values)
	}
	return s
}

// Hot reports whether the drive has reached its temperature limit.
func (s Snapshot) Hot() bool { return s.TemperatureC != nil && *s.TemperatureC >= s.LimitC }

// TemperatureLimit is what is commonly recommended – 55 °C for hard disks,
// 70 °C for SSDs – or the drive's own rated maximum if that is lower.
func TemperatureLimit(r api.Report) int {
	spinning := r.Disk.Kind == "hdd"
	if r.Drive != nil && r.Drive.RotationRPM != nil {
		spinning = *r.Drive.RotationRPM > 0
	}
	limit := 70
	if spinning {
		limit = 55
	}
	if rated := r.Values.RatedMaxTempC; rated != nil && *rated > 0 && *rated < int64(limit) {
		limit = int(*rated)
	}
	return limit
}

// Compare describes each way the drive got worse from old to new.
func Compare(old, new Snapshot) []string {
	var out []string
	if old.Level >= health.Good && new.Level > old.Level {
		out = append(out, fmt.Sprintf("health %s → %s", old.Level, new.Level))
	}
	for _, c := range Counters {
		a, b := old.Counts[c], new.Counts[c]
		if a != nil && b != nil && *b > *a {
			out = append(out, fmt.Sprintf("%s %d → %d", c, *a, *b))
		}
	}
	if new.Hot() && !old.Hot() {
		out = append(out, fmt.Sprintf("temperature %d °C (limit %d °C)", *new.TemperatureC, new.LimitC))
	}
	return out
}
