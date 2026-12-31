// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quotaforecast

import (
	"context"
	"math"
	"testing"
	"time"
)

type callbackSource struct {
	fn func() []Limit
}

func (s callbackSource) Limits(context.Context) ([]Limit, error) { return s.fn(), nil }

func TestIter47UnlockedAndFiniteGuards(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var f *Forecaster
	calledLines := false
	f = &Forecaster{
		Source: callbackSource{fn: func() []Limit {
			// Must not deadlock against Tick holding f.mu.
			_ = f.Lines()
			calledLines = true
			return []Limit{
				{Region: "us-central1", Metric: "CPUS", Limit: 10, Usage: 9, HasUsage: true},
				{Region: "us-central1", Metric: "BAD_NAN", Limit: math.NaN()},
				{Region: "us-central1", Metric: "BAD_INF", Limit: math.Inf(1)},
			}
		}},
		Warn: func(context.Context, Line) { _ = f.Lines() },
		Now:  func() time.Time { return now },
	}
	err := f.Tick(t.Context(), []Usage{
		{Region: "us-central1", Metric: "CPUS", Amount: 2},
		{Region: "us-central1", Metric: "CPUS", Amount: math.NaN()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !calledLines {
		t.Fatal("expected Source.Limits callback to run")
	}
	lines := f.Lines()
	if len(lines) != 1 || lines[0].Metric != "CPUS" || lines[0].Peak != 0 {
		t.Fatalf("unexpected lines: %+v", lines)
	}
	// Corrupt snapshot threshold falls back to DefaultThreshold.
	s := Snapshot{
		Days:      map[string]map[string]float64{"2026-12-30": {"us-central1/CPUS": 9}},
		Limits:    []Limit{{Region: "us-central1", Metric: "CPUS", Limit: 10}},
		Threshold: 0,
		Window:    "168h0m0s",
	}
	cur := s.Current(now)
	if len(cur.Lines) != 1 || !cur.Lines[0].Warn {
		t.Fatalf("expected DefaultThreshold warning, got %+v", cur.Lines)
	}
}
