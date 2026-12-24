// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cachehealth

import (
	"fmt"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/span30"
)

// cacheRun is one job with one lookup. restoreMS is the restore time of
// a hit.
type cacheRun struct {
	at         time.Duration
	hit        bool
	sec        int
	restoreMS  float64
	conclusion string
}

func cacheRuns(runs []cacheRun) []events.Record {
	var rs []events.Record
	for i, r := range runs {
		vm, at := fmt.Sprintf("jobvm-%d", i), t0.Add(r.at)
		add := func(reason events.Reason, d map[string]any) {
			o := op(0, "acme/web", vm, reason, d)
			o.Time = at.Add(-time.Duration(r.sec) * time.Second)
			rs = append(rs, o)
		}
		if r.hit {
			add(events.RestoreHit, map[string]any{"key": "deps-a", "matched_key": "deps-a", "exact": true, "version": "v1", "restore_keys": 1.0, "size": float64(200 << 20)})
			add(events.Restored, map[string]any{"key": "deps-a", "version": "v1", "bytes": float64(200 << 20), "ms": r.restoreMS})
		} else {
			add(events.RestoreMiss, map[string]any{"key": "deps-a", "version": "v1", "restore_keys": 1.0})
		}
		tl := timeline("acme/web", vm, "browser", r.sec)
		tl.Time = at
		if r.conclusion != "" {
			tl.Details["conclusion"] = r.conclusion
		}
		rs = append(rs, tl)
	}
	return rs
}

// TestSlowRestoreTrend: the job gets 8 times longer in 4 days, and most
// misses are in the first day. A hit saves 60 s at each point in time.
// The p50 of all misses is far below the p50 of all hits, but the cache
// is good: no finding.
func TestSlowRestoreTrend(t *testing.T) {
	var runs []cacheRun
	for h := range 96 {
		sec := 80 + 6*h
		runs = append(runs, cacheRun{at: time.Duration(h) * time.Hour, hit: true, sec: sec, restoreMS: 10000})
		if h > 0 && (h < 20 || h%30 == 0) {
			runs = append(runs, cacheRun{at: time.Duration(h)*time.Hour + time.Minute, sec: sec + 60})
		}
	}
	rep := Analyze(cacheRuns(runs), span30.Last(t0, 14*24*time.Hour))
	if f := find(rep, KindSlowRestore); f != nil {
		t.Errorf("slow restore from a trend: %+v", f)
	}
	if g := rep.Groups[0]; !g.MissCostKnown || g.MissCostMS < 50000 || g.MissCostMS > 70000 {
		t.Errorf("miss cost %d (known %v), want about 60000", g.MissCostMS, g.MissCostKnown)
	}
}

// mixed gives n hits and n misses, one after the other, in 4 hours each.
func mixed(n, hitS, missS int, restoreMS float64, missConclusion string) []cacheRun {
	var runs []cacheRun
	for i := range n {
		at := time.Duration(i) * 4 * time.Hour
		runs = append(runs, cacheRun{at: at, hit: true, sec: hitS, restoreMS: restoreMS},
			cacheRun{at: at + 2*time.Hour, sec: missS, conclusion: missConclusion})
	}
	return append(runs, cacheRun{at: time.Duration(n) * 4 * time.Hour, hit: true, sec: hitS, restoreMS: restoreMS})
}

func TestSlowRestoreLimits(t *testing.T) {
	for _, c := range []struct {
		name string
		runs []cacheRun
		want bool
	}{
		{"a restore of 0.8 s", mixed(10, 300, 300, 800, "success"), false},
		{"a restore of 30 s that saves nothing", mixed(10, 300, 300, 30000, "success"), true},
		{"few misses", mixed(3, 300, 300, 30000, "success"), false},
		{"failed jobs with a miss", mixed(10, 300, 60, 30000, "failure"), false},
		{"cancelled jobs with a miss", mixed(10, 300, 60, 30000, "cancelled"), false},
	} {
		rep := Analyze(cacheRuns(c.runs), span30.Last(t0, 14*24*time.Hour))
		f := find(rep, KindSlowRestore)
		if (f != nil) != c.want {
			t.Errorf("%s: finding %+v, want %v", c.name, f, c.want)
		}
		// Jobs of an install are not an experiment: never "measured".
		if f != nil && f.Basis != BasisUpperBound {
			t.Errorf("%s: basis %s", c.name, f.Basis)
		}
	}
}

// TestSlowRestoreNoise: the job time changes by more than the restore
// time from job to job, so the data does not show that a hit saves
// nothing.
func TestSlowRestoreNoise(t *testing.T) {
	runs := mixed(10, 300, 300, 10000, "success")
	for i := range runs {
		if !runs[i].hit {
			runs[i].sec += []int{-90, 80, -70, 60, -50, 90}[i/2%6]
		}
	}
	if f := find(Analyze(cacheRuns(runs), span30.Last(t0, 14*24*time.Hour)), KindSlowRestore); f != nil {
		t.Errorf("finding from noise: %+v", f)
	}
}

// TestSlowRestoreNightly: one run each day, with some minutes of jitter,
// and each second run misses. A hit saves nothing.
func TestSlowRestoreNightly(t *testing.T) {
	var runs []cacheRun
	for d := range 28 {
		at := time.Duration(d)*24*time.Hour + time.Duration(d*7%11)*time.Minute
		runs = append(runs, cacheRun{at: at, hit: d%2 == 0, sec: 300, restoreMS: 60000})
	}
	if rep := Analyze(cacheRuns(runs), span30.Last(t0, 28*24*time.Hour)); find(rep, KindSlowRestore) == nil {
		t.Errorf("no finding: %+v", rep.Groups[0])
	}
}

// TestSlowRestoreBurst: one commit removes 100 s of work and changes the
// lock file, so 6 branches miss in one hour. A hit saves 20 s at each
// point in time.
func TestSlowRestoreBurst(t *testing.T) {
	var runs []cacheRun
	for h := range 48 {
		sec := 300
		if h >= 24 {
			sec = 200
		}
		runs = append(runs, cacheRun{at: time.Duration(h) * time.Hour, hit: true, sec: sec, restoreMS: 10000})
	}
	for i := range 6 {
		runs = append(runs, cacheRun{at: 23*time.Hour + time.Duration(10+5*i)*time.Minute, sec: 220})
	}
	if f := find(Analyze(cacheRuns(runs), span30.Last(t0, 14*24*time.Hour)), KindSlowRestore); f != nil {
		t.Errorf("a good cache: %+v", f)
	}
}

// TestCompare has the limits of the comparison. A sample is h or m (a hit
// or a miss), the hour and the job time in seconds.
func TestCompare(t *testing.T) {
	type s struct {
		kind byte
		hour float64
		sec  int
	}
	series := func(n int, step float64, f func(i int, hour float64) []s) (out []s) {
		for i := range n {
			out = append(out, f(i, float64(i)*step)...)
		}
		return out
	}
	pair := func(step float64, hit, miss func(i int) int) func(int, float64) []s {
		return func(i int, h float64) []s { return []s{{'h', h, hit(i)}, {'m', h + step/2, miss(i)}} }
	}
	c := func(v int) func(int) int { return func(int) int { return v } }
	for _, tc := range []struct {
		name          string
		in            []s
		ok            bool
		cost, max     int64 // seconds
		samples, miss int
	}{
		{"8 misses, 40 s", append(series(8, 6, pair(6, c(100), c(140))), s{'h', 48, 100}), true, 40, 40, 8, 8},
		{"4 samples", append(series(4, 10, pair(10, c(100), c(140))), s{'h', 40, 100}, s{'h', 41, 100}), false, 0, 0, 0, 0},
		{"6 misses in less than a day", append(series(6, 3, pair(3, c(100), c(140))), s{'h', 18, 100}), false, 0, 0, 0, 0},
		// The 5 misses are near the same 4 hits.
		{"4 different hits", []s{{'h', 0, 100}, {'m', 2, 140}, {'m', 4, 140}, {'h', 8, 100}, {'m', 10, 140}, {'h', 14, 100}, {'m', 20, 140}, {'m', 26, 140}, {'h', 30, 100}}, false, 0, 0, 0, 0},
		{"6 misses with no hit between them", []s{{'h', 0, 100}, {'h', 1, 100}, {'h', 2, 100}, {'m', 6, 140}, {'m', 12, 140}, {'m', 18, 140}, {'m', 24, 140}, {'m', 30, 140}, {'m', 36, 140},
			{'h', 40, 100}, {'h', 41, 100}, {'h', 42, 100}}, false, 0, 0, 0, 0},
		{"5 misses in one hour, and one later", append(series(5, 0.2, pair(0.2, c(100), c(140))), s{'h', 1, 100}, s{'m', 30, 140}, s{'h', 31, 100}), false, 0, 0, 0, 0},
		// The hits are 5 days from each miss.
		{"far hits", append(series(7, 240, pair(240, c(100), c(140))), s{'h', 1680, 100}), false, 0, 0, 0, 0},
		// The job gets 24 s longer each day, and the hits are at unequal
		// distances: 1 day before and 3 days after.
		{"rare jobs with a trend", append(series(6, 96, func(i int, h float64) []s {
			return []s{{'h', h, 100 + int(h)}, {'m', h + 24.5, 124 + int(h)}}
		}), s{'h', 576, 676}), true, 0, 0, 6, 6},
		// One hit of each 6 is slow by 600 s: with 3 hits on each side it
		// has no effect.
		{"slow hits", series(12, 4, pair(4, func(i int) int { return 100 + 600*b2i(i%4 == 1) }, c(140))), true, 40, 40, 11, 11},
		// The 95 % limit of 12 differences is the 10th, not the largest.
		{"one slow miss", append(series(12, 4, pair(4, c(100), func(i int) int { return 140 + 500*b2i(i == 5) })), s{'h', 48, 100}), true, 40, 40, 12, 12},
	} {
		var in []Sample
		for _, x := range tc.in {
			in = append(in, Sample{Ended: t0.Add(time.Duration(x.hour * float64(time.Hour))), MS: int64(x.sec) * 1000, Hit: x.kind == 'h'})
		}
		got, ok := Compare(in)
		want := Comparison{CostMS: tc.cost * 1000, MaxMS: tc.max * 1000, Samples: tc.samples, Misses: tc.miss}
		near := func(a, b int64) bool { return a-b < 1000 && b-a < 1000 }
		if ok != tc.ok || ok && (!near(got.CostMS, want.CostMS) || !near(got.MaxMS, want.MaxMS) || got.Samples != want.Samples || got.Misses != want.Misses) {
			t.Errorf("%s: %+v %v, want %+v %v", tc.name, got, ok, want, tc.ok)
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
