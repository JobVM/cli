// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quotaforecast

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

type fakeSource struct {
	limits []Limit
	err    error
	calls  int
}

func (f *fakeSource) Limits(context.Context) ([]Limit, error) {
	f.calls++
	return f.limits, f.err
}

func TestForecast(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	src := &fakeSource{limits: []Limit{
		{Region: "us-central1", Metric: "N2D_CPUS", Limit: 64, Usage: 20, HasUsage: true},
		{Region: "us-central1", Metric: "INSTANCES", Limit: 100, Usage: 5, HasUsage: true},
		{Region: "us-central1", Metric: "C4A_CPUS", Limit: 24}, // Cloud Quotas: no usage
		{Region: "us-central1", Metric: "SSD_TOTAL_GB", Limit: -1},
	}}
	st := &provider.MemState{}
	var warned []Line
	f := &Forecaster{Source: src, Store: st, Key: StateKey("test"), Now: func() time.Time { return now },
		Warn: func(_ context.Context, l Line) { warned = append(warned, l) }}
	use := func(cpu, vms, c4a float64) []Usage {
		return []Usage{{"us-central1", "N2D_CPUS", cpu}, {"us-central1", "INSTANCES", vms}, {"us-central1", "C4A_CPUS", c4a}}
	}
	// Two days ago: a peak of 40 N2D vCPUs and 20 C4A vCPUs.
	now = now.Add(-48 * time.Hour)
	if err := f.Tick(ctx, use(40, 10, 20)); err != nil {
		t.Fatal(err)
	}
	if src.calls != 1 || len(warned) != 1 || warned[0].Metric != "C4A_CPUS" {
		t.Fatalf("calls %d warned %+v", src.calls, warned)
	}
	// Today: less use. The limits are read again (older than 1 h).
	now = now.Add(48 * time.Hour)
	if err := f.Tick(ctx, use(16, 4, 0)); err != nil {
		t.Fatal(err)
	}
	if src.calls != 2 {
		t.Errorf("limit reads %d", src.calls)
	}
	lines := map[string]Line{}
	for _, l := range f.Lines() {
		lines[l.Metric] = l
	}
	if len(lines) != 3 {
		t.Fatalf("lines %+v (no line for a limit of -1)", f.Lines())
	}
	// N2D: peak 40 (two days ago); other use = 20 - 16 = 4; 44/64.
	n := lines["N2D_CPUS"]
	if n.Peak != 40 || n.PeakDay != "2026-11-21" || n.Other != 4 || n.Forecast != 44 || math.Abs(n.Headroom-20.0/64) > 1e-9 || n.Warn {
		t.Errorf("n2d %+v", n)
	}
	// C4A: 20 of 24 > 80 %: a warning again on a new day.
	if c := lines["C4A_CPUS"]; !c.Warn || c.Other != 0 || len(warned) != 2 || !strings.Contains(c.Text(), "83% used") {
		t.Errorf("c4a %+v warned %d %s", c, len(warned), c.Text())
	}
	// The same day: no new warning, no new limit read.
	now = now.Add(10 * time.Minute)
	_ = f.Tick(ctx, use(0, 0, 0))
	if len(warned) != 2 || src.calls != 2 {
		t.Errorf("warned %d calls %d", len(warned), src.calls)
	}

	// A second controller instance with an empty memory reads the stored
	// peaks and warnings.
	g := &Forecaster{Source: src, Store: st, Key: StateKey("test"), Now: func() time.Time { return now },
		Warn: func(_ context.Context, l Line) { warned = append(warned, l) }}
	if err := g.Tick(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if len(warned) != 2 {
		t.Errorf("second instance warned again: %d", len(warned))
	}
	if l := g.Lines(); len(l) != 3 || l[0].Peak == 0 {
		t.Errorf("second instance lines %+v", l)
	}

	// After the window, the old peak is gone.
	now = now.Add(8 * 24 * time.Hour)
	_ = f.Tick(ctx, use(8, 2, 0))
	for _, l := range f.Lines() {
		if l.Metric == "N2D_CPUS" && l.Peak != 8 {
			t.Errorf("after the window: %+v", l)
		}
	}
	raw, _, _ := st.Get(ctx, StateKey("test"))
	var s Snapshot
	if err := json.Unmarshal(raw, &s); err != nil || len(s.Days) > 8 || s.Threshold != DefaultThreshold || s.Window != "168h0m0s" {
		t.Errorf("stored %v %+v", err, s)
	}
}

func TestForecastReadError(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	src := &fakeSource{limits: []Limit{{Region: "r", Metric: "CPUS", Limit: 10, Usage: 9, HasUsage: true}}}
	f := &Forecaster{Source: src, Now: func() time.Time { return now }, Threshold: 0.5}
	if err := f.Tick(ctx, []Usage{{"r", "CPUS", 2}}); err != nil {
		t.Fatal(err)
	}
	// other = 9 - 2 = 7, forecast 9 > 0.5 x 10.
	if l := f.Lines(); len(l) != 1 || l[0].Forecast != 9 || !l[0].Warn {
		t.Fatalf("lines %+v", l)
	}
	// A failed read keeps the old limits and tries again at the next tick.
	now = now.Add(2 * time.Hour)
	src.err = errors.New("denied")
	if err := f.Tick(ctx, nil); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Errorf("err %v", err)
	}
	if l := f.Lines(); len(l) != 1 || snapError(f) != "denied" {
		t.Errorf("lines %+v error %q", l, snapError(f))
	}
	now = now.Add(10 * time.Minute)
	src.err = nil
	if err := f.Tick(ctx, nil); err != nil || src.calls != 3 || snapError(f) != "" {
		t.Errorf("err %v calls %d", err, src.calls)
	}
}

// snapError returns the error of the last tick.
func snapError(f *Forecaster) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.snap.Error
}
