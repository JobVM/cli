// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package quotaforecast compares the regional quotas of the cloud with the
// peak use of the install in the last days (docs/quotas.md, "Quota
// headroom forecast").
//
// The janitor calls Tick with the quota use of the live runner VMs. The
// forecaster keeps the peak of each day per region and quota metric in the
// state store, reads the limits from the provider at most once per
// Interval, and computes the headroom: the part of the limit that stays
// free when the peak of the window comes again. When the peak would use
// more than Threshold of a limit, it calls Warn once per day and quota.
//
// The package has no cloud SDK: a provider gives the limits (Source) and
// turns its VMs into quota use.
package quotaforecast

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/provider"
)

// Defaults.
const (
	DefaultInterval  = time.Hour
	DefaultWindow    = 7 * 24 * time.Hour
	DefaultThreshold = 0.8
)

// StateKey is the state store key of the forecast of an environment.
func StateKey(env string) string { return "quota/" + env + "/forecast" }

// Usage is the amount of one quota metric that the live VMs of the
// install use in a region.
type Usage struct {
	Region string
	Metric string
	Amount float64
}

// Limit is one regional quota of the provider. Usage is the use of the
// whole project (all installs and other VMs) when the provider gives it.
type Limit struct {
	Region   string  `json:"region"`
	Metric   string  `json:"metric"`
	Limit    float64 `json:"limit"`
	Usage    float64 `json:"usage,omitempty"`
	HasUsage bool    `json:"has_usage,omitempty"`
}

// Source reads the quota limits of the regions of the install plan.
type Source interface {
	Limits(ctx context.Context) ([]Limit, error)
}

// Line is the forecast of one quota.
type Line struct {
	Region string  `json:"region"`
	Metric string  `json:"metric"`
	Limit  float64 `json:"limit"`
	// Peak is the largest use of the install in the window (a sample at
	// each janitor tick), and PeakDay its UTC day.
	Peak    float64 `json:"peak"`
	PeakDay string  `json:"peak_day,omitempty"`
	// Other is the use of the project that is not this install, at the
	// time the limits were read (project usage minus own use then).
	Other    float64 `json:"other"`
	Forecast float64 `json:"forecast"` // Peak + Other
	// Headroom is (Limit - Forecast) / Limit: 1 is all free, 0 is full,
	// below 0 the peak does not fit.
	Headroom float64 `json:"headroom"`
	Warn     bool    `json:"warn,omitempty"`
}

// Ratio is Forecast / Limit.
func (l Line) Ratio() float64 { return 1 - l.Headroom }

// Text is one line for logs and the doctor.
func (l Line) Text() string {
	s := fmt.Sprintf("%s %s: peak %s", l.Region, l.Metric, num(l.Peak))
	if l.PeakDay != "" {
		s += " (" + l.PeakDay + ")"
	}
	if l.Other > 0 {
		s += fmt.Sprintf(" + other use %s", num(l.Other))
	}
	return s + fmt.Sprintf(" of limit %s: %.0f%% used at the peak, headroom %.0f%%", num(l.Limit), 100*l.Ratio(), 100*l.Headroom)
}

func num(v float64) string { return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") }

// Snapshot is the stored state.
type Snapshot struct {
	// Days has the peak use of each UTC day: day -> "region/metric" -> amount.
	Days map[string]map[string]float64 `json:"days"`
	// Read is the time of the last limit read, Limits its result and
	// OwnAtRead the own use at that time.
	Read      time.Time          `json:"read,omitzero"`
	Limits    []Limit            `json:"limits,omitempty"`
	OwnAtRead map[string]float64 `json:"own_at_read,omitempty"`
	Error     string             `json:"error,omitempty"`
	// Warned has the UTC day of the last warning per "region/metric".
	Warned    map[string]string `json:"warned,omitempty"`
	Lines     []Line            `json:"lines,omitempty"`
	Threshold float64           `json:"threshold"`
	Window    string            `json:"window"`
}

// Forecaster keeps the peaks and the limits. Use one per install.
type Forecaster struct {
	Source Source
	// Store keeps the snapshot for all controller instances and the
	// doctor. Nil: memory only.
	Store     provider.StateStore
	Key       string        // the state key; "" is StateKey("production")
	Interval  time.Duration // the time between two limit reads; 0 is DefaultInterval
	Window    time.Duration // the peak window; 0 is DefaultWindow
	Threshold float64       // the warning ratio; 0 is DefaultThreshold
	// Warn reports a quota whose peak would use more than Threshold of
	// the limit, once per UTC day and quota. Nil: a log line only.
	Warn func(ctx context.Context, l Line)
	Log  *slog.Logger
	Now  func() time.Time

	tickMu sync.Mutex // serializes Tick without blocking Lines
	mu     sync.Mutex
	snap   Snapshot
}

func (f *Forecaster) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func (f *Forecaster) key() string {
	if f.Key == "" {
		return StateKey("production")
	}
	return f.Key
}

func (f *Forecaster) settings() (time.Duration, time.Duration, float64) {
	iv, win, th := f.Interval, f.Window, f.Threshold
	if iv <= 0 {
		iv = DefaultInterval
	}
	if win <= 0 {
		win = DefaultWindow
	}
	if th <= 0 || th > 1 {
		th = DefaultThreshold
	}
	return iv, win, th
}

func key(region, metric string) string { return region + "/" + metric }

// Sum adds the use of the VMs per region and metric.
func Sum(us []Usage) map[string]float64 {
	m := map[string]float64{}
	for _, u := range us {
		m[key(u.Region, u.Metric)] += u.Amount
	}
	return m
}

// Lines returns the forecast of the last tick (the gauge
// jobvm_quota_headroom).
func (f *Forecaster) Lines() []Line {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.snap.Lines)
}

func isFinite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// Tick adds a sample of the live use, reads the limits when they are
// older than Interval, computes the forecast, warns, and stores the
// snapshot. An error of the limit read stays in the snapshot; the last
// limits stay in use.
func (f *Forecaster) Tick(ctx context.Context, live []Usage) error {
	f.tickMu.Lock()
	defer f.tickMu.Unlock()
	iv, win, th := f.settings()
	now := f.now().UTC()
	day := now.Format(time.DateOnly)
	own := Sum(live)
	for k, v := range own {
		if !isFinite(v) || v < 0 {
			delete(own, k)
		}
	}
	f.mu.Lock()
	s := merge(f.snap, Snapshot{})
	f.mu.Unlock()
	if f.Store != nil {
		raw, _, err := f.Store.Get(ctx, f.key())
		if err != nil {
			return fmt.Errorf("quota forecast: read state: %w", err)
		}
		if len(raw) > 0 {
			var stored Snapshot
			if err := json.Unmarshal(raw, &stored); err == nil {
				s = merge(s, stored)
			}
		}
	}
	if s.Days == nil {
		s.Days = map[string]map[string]float64{}
	}
	if s.Days[day] == nil {
		s.Days[day] = map[string]float64{}
	}
	for k, v := range own {
		s.Days[day][k] = math.Max(s.Days[day][k], v)
	}
	oldest := now.Add(-win).Format(time.DateOnly)
	newest := now.Add(24 * time.Hour).Format(time.DateOnly)
	s.prune(oldest, newest)
	var readErr error
	if f.Source != nil && (s.Read.IsZero() || now.Sub(s.Read) >= iv) {
		ls, err := f.Source.Limits(ctx)
		switch {
		case err != nil:
			readErr = err
			s.Error = err.Error()
			// Try again at the next tick, not after a full interval.
		default:
			s.Read, s.Limits, s.OwnAtRead, s.Error = now, ls, own, ""
		}
	}
	s.Threshold, s.Window = th, win.String()
	s.Lines = compute(&s, th)
	if s.Warned == nil {
		s.Warned = map[string]string{}
	}
	var toWarn []Line
	for _, l := range s.Lines {
		k := key(l.Region, l.Metric)
		if !l.Warn || s.Warned[k] == day {
			continue
		}
		s.Warned[k] = day
		toWarn = append(toWarn, l)
	}
	f.mu.Lock()
	f.snap = s
	f.mu.Unlock()
	for _, l := range toWarn {
		if f.Log != nil {
			f.Log.Warn("quota forecast: the peak of the last days would use most of a quota", "region", l.Region, "metric", l.Metric,
				"limit", l.Limit, "peak", l.Peak, "other", l.Other, "headroom", l.Headroom)
		}
		if f.Warn != nil {
			f.Warn(ctx, l)
		}
	}
	if f.Store != nil {
		snap := s
		err := provider.UpdateState(ctx, f.Store, f.key(), func(old []byte) ([]byte, error) {
			out := snap
			if len(old) > 0 {
				var stored Snapshot
				if json.Unmarshal(old, &stored) == nil {
					out = merge(snap, stored)
					// The stored state can have days that are older than the
					// window: merge brings them back.
					out.prune(oldest, newest)
					out.Lines = compute(&out, th)
				}
			}
			return json.Marshal(out)
		})
		if err != nil {
			return fmt.Errorf("quota forecast: write state: %w", err)
		}
	}
	if readErr != nil {
		return fmt.Errorf("quota forecast: read limits: %w", readErr)
	}
	return nil
}

// prune deletes the days and the warnings before the UTC day oldest and
// after the day newest. A day in the future comes from a wrong clock.
func (s *Snapshot) prune(oldest, newest string) {
	maps.DeleteFunc(s.Days, func(d string, _ map[string]float64) bool { return d < oldest || d > newest })
	maps.DeleteFunc(s.Warned, func(_, d string) bool { return d < oldest || d > newest })
}

// Current returns the snapshot with lines that use only the days of the
// window before the last tick. A controller of JobVM 1.2.1 or older keeps
// older days in the state. A day more than 1 day after now does not count:
// it comes from a wrong clock and would hide the real days. A snapshot without days or without a valid
// window stays as it is.
func (s Snapshot) Current(now time.Time) Snapshot {
	win, err := time.ParseDuration(s.Window)
	if err != nil || win <= 0 {
		return s
	}
	// Each tick adds its own day, so the last day is the day of the last tick.
	newest := now.UTC().Add(24 * time.Hour).Format(time.DateOnly)
	var last time.Time
	for d := range s.Days {
		if t, err := time.Parse(time.DateOnly, d); err == nil && d <= newest && t.After(last) {
			last = t
		}
	}
	if last.IsZero() {
		return s
	}
	out := merge(s, Snapshot{})
	out.prune(last.Add(-win).Format(time.DateOnly), newest)
	th := s.Threshold
	if !isFinite(th) || th <= 0 || th > 1 {
		th = DefaultThreshold
	}
	out.Lines = compute(&out, th)
	return out
}

// merge joins two snapshots: the larger peak of each day and quota, the
// newer limit read, and the newer warning day.
func merge(a, b Snapshot) Snapshot {
	out := a
	out.Days = map[string]map[string]float64{}
	for _, src := range []map[string]map[string]float64{a.Days, b.Days} {
		for d, m := range src {
			if out.Days[d] == nil {
				out.Days[d] = map[string]float64{}
			}
			for k, v := range m {
				if isFinite(v) && v >= 0 {
					out.Days[d][k] = math.Max(out.Days[d][k], v)
				}
			}
		}
	}
	if b.Read.After(a.Read) {
		out.Read, out.Limits, out.OwnAtRead, out.Error = b.Read, b.Limits, b.OwnAtRead, b.Error
	}
	out.Warned = maps.Clone(a.Warned)
	if out.Warned == nil {
		out.Warned = map[string]string{}
	}
	for k, d := range b.Warned {
		if d > out.Warned[k] {
			out.Warned[k] = d
		}
	}
	return out
}

// compute makes the lines from the peaks and the limits. A limit of 0 or
// less, or above 1e15, is no limit (no line).
func compute(s *Snapshot, threshold float64) []Line {
	var out []Line
	for _, l := range s.Limits {
		if !isFinite(l.Limit) || l.Limit <= 0 || l.Limit > 1e15 {
			continue
		}
		k := key(l.Region, l.Metric)
		line := Line{Region: l.Region, Metric: l.Metric, Limit: l.Limit}
		for d, m := range s.Days {
			if v := m[k]; isFinite(v) && (v > line.Peak || (v == line.Peak && v > 0 && d > line.PeakDay)) {
				line.Peak, line.PeakDay = v, d
			}
		}
		if l.HasUsage && isFinite(l.Usage) {
			ownAt := s.OwnAtRead[k]
			if !isFinite(ownAt) {
				ownAt = 0
			}
			line.Other = math.Max(0, l.Usage-ownAt)
		}
		line.Forecast = line.Peak + line.Other
		line.Headroom = (l.Limit - line.Forecast) / l.Limit
		line.Warn = line.Forecast > threshold*l.Limit
		out = append(out, line)
	}
	slices.SortFunc(out, func(a, b Line) int {
		if c := strings.Compare(a.Region, b.Region); c != 0 {
			return c
		}
		return strings.Compare(a.Metric, b.Metric)
	})
	return out
}
