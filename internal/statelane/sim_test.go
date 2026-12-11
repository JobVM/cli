// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package statelane

import (
	"context"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jobvm/cli/provider"
)

// countStore counts the reads.
type countStore struct {
	provider.MemState
	gets atomic.Int64
}

func (c *countStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.gets.Add(1)
	return c.MemState.Get(ctx, key)
}

// simOption is one join design of the simulation.
type simOption struct {
	count  int  // the lanes of a period
	tries  int  // the random tries (0: joinLanes)
	noScan bool // no scan after the random tries
}

// simResult is the result of one simulation.
type simResult struct {
	shared   float64 // the part of the runs with a lane of two owners
	reads    float64 // the reads for each join (mean)
	maxReads int64   // the reads of one join (maximum; not for concurrent runs)
}

// simulate runs trials runs. In one run, slots index slots (each with
// its own Lane) join one period, one after the other; with concurrent,
// all at the same time.
func simulate(t *testing.T, o simOption, slots, trials int, concurrent bool) simResult {
	t.Helper()
	var shared int
	var reads, maxReads int64
	for range trials {
		st := &countStore{}
		keys := make([]string, slots)
		join := func(i int) {
			l := &Lane{Store: st, Prefix: "p", Count: o.count, tries: o.tries, noScan: o.noScan}
			k, err := l.Join(ctx, "d")
			if err != nil {
				t.Error(err)
			}
			keys[i] = k
		}
		if concurrent {
			var wg sync.WaitGroup
			for i := range slots {
				wg.Go(func() { join(i) })
			}
			wg.Wait()
		} else {
			for i := range slots {
				before := st.gets.Load()
				join(i)
				maxReads = max(maxReads, st.gets.Load()-before)
			}
		}
		reads += st.gets.Load()
		seen := map[string]bool{}
		for _, k := range keys {
			if seen[k] {
				shared++
				break
			}
			seen[k] = true
		}
	}
	return simResult{
		shared:   float64(shared) / float64(trials),
		reads:    float64(reads) / float64(trials*slots),
		maxReads: maxReads,
	}
}

// TestJoinSimulation checks the design of the pending index (256 lanes,
// 8 random tries, then the scan): no lane with two owners at 80 slots
// (10 instances with 8 index lanes each) and at 160 slots. With
// STATELANE_SIM=1 it logs the table of all options of the scalability
// study (2026-11-28); STATELANE_SIM_TRIALS sets the runs (default 2000;
// a tenth for the options with the scan and for the concurrent runs).
func TestJoinSimulation(t *testing.T) {
	if os.Getenv("STATELANE_SIM") != "" {
		options := []simOption{
			{count: 128, tries: 8, noScan: true},
			{count: 128, tries: 16, noScan: true},
			{count: 128, tries: 32, noScan: true},
			{count: 256, tries: 8, noScan: true},
			{count: 256, tries: 16, noScan: true},
			{count: 512, tries: 8, noScan: true},
			{count: 128, tries: 8},
			{count: 192, tries: 8},
			{count: 256, tries: 8},
		}
		trials := 2000
		if s := os.Getenv("STATELANE_SIM_TRIALS"); s != "" {
			trials, _ = strconv.Atoi(s)
		}
		for _, o := range options {
			n := trials
			if !o.noScan {
				n = max(trials/10, 1) // a scan reads many marks
			}
			for _, slots := range []int{40, 80, 120, 160} {
				r := simulate(t, o, slots, n, false)
				c := simulate(t, o, slots, max(n/10, 1), true)
				t.Logf("lanes %d, tries %d, scan %v, slots %d, runs %d: shared %.2f %% (concurrent %.1f %%), reads for each join %.2f (max %d), reader %d",
					o.count, o.tries, !o.noScan, slots, n, 100*r.shared, 100*c.shared, r.reads, r.maxReads, 2*o.count)
			}
		}
		return
	}
	for _, slots := range []int{80, 160} {
		for _, concurrent := range []bool{false, true} {
			r := simulate(t, simOption{count: 256}, slots, 20, concurrent)
			if r.shared > 0 {
				t.Errorf("%d slots (concurrent %v): %.0f %% of the runs share a lane, want 0", slots, concurrent, 100*r.shared)
			}
		}
	}
	// With more slots than lanes, the scan finds no free lane: the join
	// shares a lane and has no error.
	if r := simulate(t, simOption{count: 8}, 9, 5, false); r.shared != 1 {
		t.Errorf("9 slots in 8 lanes: shared %.0f %%, want 100 %%", 100*r.shared)
	}
}
