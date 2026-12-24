// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quotaforecast

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// oldState is a state as JobVM 1.2.1 left it: 11-24 is older than the
// window of 12-22, and has the largest peak.
func oldState(t *testing.T, read time.Time) []byte {
	t.Helper()
	s := Snapshot{
		Days: map[string]map[string]float64{
			"2026-11-24": {"r1/CPUS": 60},
			"2026-12-15": {"r1/CPUS": 12},
			"2026-12-21": {"r1/CPUS": 20},
			"2027-03-01": {"r1/CPUS": 61},
		},
		Read: read, Limits: []Limit{{Region: "r1", Metric: "CPUS", Limit: 64}},
		Warned:    map[string]string{"r1/CPUS": "2026-11-24"},
		Threshold: 0.8, Window: "168h0m0s",
	}
	s.Lines = compute(&s, 0.8)
	if !s.Lines[0].Warn {
		t.Fatal("the old day must give a warning in the old state")
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func checkWindow(t *testing.T, st provider.StateStore) {
	t.Helper()
	raw, _, err := st.Get(context.Background(), StateKey("test"))
	if err != nil {
		t.Fatal(err)
	}
	var s Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Days["2026-11-24"]; ok {
		t.Errorf("the stored state keeps a day that is older than the window: %v", s.Days)
	}
	if _, ok := s.Days["2027-03-01"]; ok {
		t.Errorf("the stored state keeps a day in the future: %v", s.Days)
	}
	if s.Days["2026-12-15"]["r1/CPUS"] != 12 {
		t.Errorf("the oldest day of the window is gone: %v", s.Days)
	}
	if d := s.Warned["r1/CPUS"]; d != "" {
		t.Errorf("the stored state keeps an old warning day %s", d)
	}
	if len(s.Lines) != 1 || s.Lines[0].Peak != 20 || s.Lines[0].PeakDay != "2026-12-21" || s.Lines[0].Warn {
		t.Errorf("the stored lines use the old day: %+v", s.Lines)
	}
}

// interleave writes data to the store between the read and the write of a
// tick: a second controller that writes at the same time.
type interleave struct {
	provider.StateStore
	gets int
	data []byte
}

func (i *interleave) Get(ctx context.Context, key string) ([]byte, string, error) {
	i.gets++
	if i.gets == 2 {
		_, ver, err := i.StateStore.Get(ctx, key)
		if err != nil {
			return nil, "", err
		}
		if err := i.StateStore.Put(ctx, key, i.data, ver); err != nil {
			return nil, "", err
		}
	}
	return i.StateStore.Get(ctx, key)
}

func TestStoredStateKeepsTheWindow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	tick := func(st provider.StateStore) {
		t.Helper()
		f := &Forecaster{Store: st, Key: StateKey("test"), Now: func() time.Time { return now }}
		if err := f.Tick(ctx, []Usage{{"r1", "CPUS", 4}}); err != nil {
			t.Fatal(err)
		}
	}
	old := oldState(t, now.Add(-10*time.Minute))
	t.Run("old day in the store", func(t *testing.T) {
		st := &provider.MemState{}
		if err := st.Put(ctx, StateKey("test"), old, ""); err != nil {
			t.Fatal(err)
		}
		tick(st)
		checkWindow(t, st)
	})
	t.Run("a second controller writes an old day during the tick", func(t *testing.T) {
		st := &provider.MemState{}
		tick(&interleave{StateStore: st, data: old})
		checkWindow(t, st)
	})
}

// The doctor can be newer than the controller: Current leaves the old days
// of a 1.2.1 state out.
func TestCurrent(t *testing.T) {
	var s Snapshot
	if err := json.Unmarshal(oldState(t, time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)), &s); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 10, 5, 0, 0, time.UTC)
	c := s.Current(now)
	// The last tick was on 12-21: 12-14 is the oldest day.
	if len(c.Lines) != 1 || c.Lines[0].Peak != 20 || c.Lines[0].Warn || len(c.Days) != 2 {
		t.Errorf("current %+v", c)
	}
	if len(s.Days) != 4 {
		t.Error("Current changed its input")
	}
	// A day far in the future must not move the window: 12-21 stays.
	s.Days["2027-03-01"] = map[string]float64{}
	s.Days["2026-12-21"]["r1/CPUS"] = 62
	if c := s.Current(now); len(c.Lines) != 1 || c.Lines[0].Peak != 62 || !c.Lines[0].Warn || len(c.Days) != 2 {
		t.Errorf("with a future day: %+v", c)
	}
	// Tomorrow counts: the clock of the controller can be a little ahead.
	delete(s.Days, "2027-03-01")
	s.Days["2026-12-22"] = map[string]float64{"r1/CPUS": 63}
	if c := s.Current(now); len(c.Lines) != 1 || c.Lines[0].Peak != 63 {
		t.Errorf("with the day of tomorrow: %+v", c)
	}
	// Without days, or with a window that is not a duration: no change.
	for _, x := range []Snapshot{{Window: "168h0m0s", Lines: s.Lines}, {Days: s.Days, Window: "x", Lines: s.Lines}} {
		if got := x.Current(now); len(got.Lines) != 1 || !got.Lines[0].Warn {
			t.Errorf("changed %+v", got)
		}
	}
}
