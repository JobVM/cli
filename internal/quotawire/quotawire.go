// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package quotawire holds the stored form of the quota view
// (docs/capacity-advice.md, "Quota-aware launches"): the state key, the
// quota need of a request, the skip counts, the snapshot, and the hints
// that the doctor and the console show.
//
// The launcher writes the snapshot (internal/quotaview). The doctor of
// the jobvm CLI reads it. The reservation algorithm stays in
// internal/quotaview, so that the jobvm CLI can read the snapshot
// without it (the design notes).
package quotawire

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/quotaforecast"
)

// Limit is one regional quota: the limit and the usage of the project.
type Limit = quotaforecast.Limit

// Source reads the regional limits and the usage of the project.
type Source = quotaforecast.Source

// The windows of the hints.
const (
	// SkipWindow: a skip count older than this goes out of the hints.
	SkipWindow = 24 * time.Hour
	// BurstWindow: the jobs that waited in this time before the last skip
	// make the size of the burst (Hint.Ask).
	BurstWindow = time.Hour
)

// StateKey is the state store key of the view of an environment.
func StateKey(env string) string { return "quota/" + env + "/view" }

// Need is the amount of one quota metric that one request uses.
type Need struct {
	Metric string
	Amount float64
	// Unless names a metric that replaces this need when the region has
	// a limit for it. GCE: a spot VM uses PREEMPTIBLE_CPUS instead of the
	// family quota when the project has that quota.
	Unless string
	// Zonal tells that the limit is per zone: the view uses the limit of
	// the zone of the request. A zonal Limit has the zone name in Region.
	// GCE: the Hyperdisk Balanced IOPS and throughput quotas.
	Zonal bool
}

// Skip counts the launch options that one quota skipped.
type Skip struct {
	Region string    `json:"region"`
	Metric string    `json:"metric"`
	Limit  float64   `json:"limit"`
	PerVM  float64   `json:"per_vm"` // the need of the last skipped request
	Count  int       `json:"count"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
	// Names are the VM names (one per job) that waited, with their need
	// and the time of the last skip.
	Names map[string]SkipName `json:"names,omitempty"`
}

// SkipName is one waiting VM of a Skip.
type SkipName struct {
	Need float64   `json:"need"`
	At   time.Time `json:"at"`
}

// Snapshot is the stored state of the view.
type Snapshot struct {
	Read    time.Time        `json:"read,omitzero"` // the start of the last good limit read
	Limits  []Limit          `json:"limits,omitempty"`
	Error   string           `json:"error,omitempty"` // the error of the last read
	ErrorAt time.Time        `json:"error_at,omitzero"`
	Skips   map[string]*Skip `json:"skips,omitempty"` // key: region/metric
	// Refreshing is the start of a background limit read of one
	// controller instance (a lease, quotaview.RefreshLease). The other
	// instances do not read the limits while the lease is active.
	Refreshing time.Time `json:"refreshing,omitzero"`
}

// SkipKey is the key of a Skip in Snapshot.Skips.
func SkipKey(region, metric string) string { return region + "/" + metric }

// Num writes a number with at most one decimal.
func Num(v float64) string { return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") }

// Hint is the advice for one quota that skipped launch options: the VMs
// of the last skipped size that fit the limit, and a limit for the burst.
type Hint struct {
	Region string
	Metric string
	Limit  float64
	PerVM  float64
	Fits   int     // VMs of PerVM that the limit holds
	Ask    float64 // the limit plus the need of the jobs that waited in the burst
	Count  int     // the skipped options in SkipWindow
	Last   time.Time
}

// Hints returns the hints of the skips of the last SkipWindow, largest
// count first.
func Hints(s Snapshot, now time.Time) []Hint {
	var out []Hint
	for _, x := range s.Skips {
		if x == nil || now.Sub(x.Last) > SkipWindow || math.IsNaN(x.PerVM) || math.IsInf(x.PerVM, 0) || x.PerVM <= 0 || math.IsNaN(x.Limit) || math.IsInf(x.Limit, 0) || x.Limit < 0 {
			continue
		}
		h := Hint{Region: x.Region, Metric: x.Metric, Limit: x.Limit, PerVM: x.PerVM, Count: x.Count, Last: x.Last}
		h.Fits = int(math.Floor(x.Limit / x.PerVM))
		wait := 0.0
		for _, n := range x.Names {
			if x.Last.Sub(n.At) <= BurstWindow {
				wait += n.Need
			}
		}
		if wait == 0 {
			wait = x.PerVM
		}
		h.Ask = math.Ceil((x.Limit+wait)/x.PerVM) * x.PerVM
		out = append(out, h)
	}
	slices.SortFunc(out, func(a, b Hint) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(SkipKey(a.Region, a.Metric), SkipKey(b.Region, b.Metric))
	})
	return out
}

// Name is the short quota name: C4D for C4D_CPUS, else the metric.
func (h Hint) Name() string {
	if f, ok := strings.CutSuffix(h.Metric, "_CPUS"); ok && f != "" && f != "PREEMPTIBLE" {
		return f
	}
	return h.Metric
}

// Unit is the unit of the metric.
func (h Hint) Unit() string {
	switch {
	case strings.HasSuffix(h.Metric, "CPUS"):
		return "vCPU"
	case strings.HasSuffix(h.Metric, "_GB"):
		return "GB"
	case h.Metric == "IN_USE_ADDRESSES":
		return "addresses"
	case strings.HasSuffix(h.Metric, "_IOPS"):
		return "IOPS"
	case strings.HasSuffix(h.Metric, "_THROUGHPUT"):
		return "MiB/s" // HDB-TOTAL-THROUGHPUT counts the provisioned MiB/s (providers/gcp/doctor/diskfast.go)
	}
	return ""
}

// Text is the hint for the doctor and the console.
func (h Hint) Text() string {
	u := h.Unit()
	unit := func(v float64) string {
		if u == "" {
			return Num(v)
		}
		return Num(v) + " " + u
	}
	each := " of " + unit(h.PerVM)
	if h.PerVM == 1 && (u == "" || u == "addresses") {
		each = "" // one VM uses one: INSTANCES, IN_USE_ADDRESSES
	}
	return fmt.Sprintf("your %s quota in %s (%s) limits bursts to %d VMs%s; request %s (%d launch options skipped in the last 24 h)",
		h.Name(), h.Region, unit(h.Limit), h.Fits, each, Num(h.Ask), h.Count)
}
