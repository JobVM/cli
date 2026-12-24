// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cachehealth

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// The comparison of jobs with a cache miss and jobs with an exact hit.
//
// The p50 of all misses minus the p50 of all hits is wrong when the job
// time has a trend: on a real install a job got 8 times longer in 4 days,
// most misses were in the first day, and the cache looked harmful. So
// Compare looks at each miss alone, against the hits that ended just
// before it and just after it.
const (
	// CompareWindow is the longest time from a miss to a hit that it is
	// compared with.
	CompareWindow = 24 * time.Hour
	// CompareRareWindow is this time for a job that runs about once a day
	// or less: a miss with no hit in CompareWindow on one side. The miss is
	// then compared with one hit on each side, on the line between them, so
	// a steady trend has no effect here too.
	CompareRareWindow = 4 * 24 * time.Hour
	// CompareBurst: the misses with no hit between them, and the misses in
	// this time, are one sample. One change (a new lock file on many
	// branches) causes all of them.
	CompareBurst = time.Hour
	// CompareMinSpread is the shortest time from the first sample to the
	// last one. Samples of some hours can all be near one step of the job
	// time.
	CompareMinSpread = 24 * time.Hour
	// CompareHits is the most hits on each side of a miss. Both sides
	// have the same number of hits, so a steady trend has no effect.
	CompareHits = 3
	// CompareMinJobs is the number of samples (bursts of misses with hits
	// on both sides) that Compare needs. Two samples have a hit between
	// them, so there is also one hit more than samples.
	CompareMinJobs = 5
	// MinSlowRestoreMS: a restore below this time gives no slow_restore
	// finding. GitHub gives the job times in whole seconds, and the job
	// time changes by more than this from run to run.
	MinSlowRestoreMS = 5000
)

// Sample is one successful job of a workflow job.
type Sample struct {
	Ended time.Time
	MS    int64 // the job time
	Hit   bool  // an exact hit; false: a miss
}

// Comparison tells how much longer a job with a miss takes than a job
// with an exact hit at the same time. The hit jobs include the restore.
type Comparison struct {
	// CostMS is the p50 of the differences.
	CostMS int64
	// MaxMS is the upper limit of CostMS: the true p50 is below it with a
	// confidence of 95 % (one side, sign test).
	MaxMS int64
	// Misses is the number of the compared misses. Samples is the number
	// of independent samples of them (CompareBurst).
	Misses  int
	Samples int
}

// Compare compares the jobs of one workflow job. ok is false when there
// are too few jobs. The jobs that failed or were cancelled must not be
// in the list: they end early for another reason.
func Compare(in []Sample) (c Comparison, ok bool) {
	var hits, misses []Sample
	for _, s := range in {
		if s.Hit {
			hits = append(hits, s)
		} else {
			misses = append(misses, s)
		}
	}
	if len(hits) < CompareMinJobs || len(misses) < CompareMinJobs {
		return Comparison{}, false
	}
	slices.SortStableFunc(hits, func(a, b Sample) int {
		return cmp.Or(a.Ended.Compare(b.Ended), cmp.Compare(a.MS, b.MS))
	})
	slices.SortStableFunc(misses, func(a, b Sample) int {
		return cmp.Or(a.Ended.Compare(b.Ended), cmp.Compare(a.MS, b.MS))
	})
	var diffs, burst []int64  // one value for each sample; the misses of the open sample
	var first, last time.Time // the first and the last sample
	lastGap := -1             // the place of the open sample between the hits
	closeBurst := func() {
		if len(burst) > 0 {
			slices.Sort(burst)
			diffs = append(diffs, p50(burst))
			burst = nil
		}
	}
	for _, m := range misses {
		at, _ := slices.BinarySearchFunc(hits, m.Ended, func(h Sample, t time.Time) int { return h.Ended.Compare(t) })
		n := 0
		for n < CompareHits && at-n-1 >= 0 && at+n < len(hits) &&
			m.Ended.Sub(hits[at-n-1].Ended) <= CompareWindow && hits[at+n].Ended.Sub(m.Ended) <= CompareWindow {
			n++
		}
		var hitMS int64
		if n > 0 {
			near := make([]int64, 0, 2*CompareHits)
			for i := at - n; i < at+n; i++ {
				near = append(near, hits[i].MS)
			}
			slices.Sort(near)
			hitMS = (near[n-1] + near[n]) / 2
		} else {
			if at == 0 || at == len(hits) {
				continue
			}
			a, b := hits[at-1], hits[at]
			before, after := m.Ended.Sub(a.Ended), b.Ended.Sub(m.Ended)
			if before > CompareRareWindow || after > CompareRareWindow {
				continue
			}
			hitMS = a.MS + int64(float64(b.MS-a.MS)*float64(before)/float64(before+after))
		}
		c.Misses++
		if at != lastGap && (last.IsZero() || m.Ended.Sub(last) >= CompareBurst) {
			closeBurst()
			last = m.Ended
			if first.IsZero() {
				first = m.Ended
			}
		}
		lastGap = at
		burst = append(burst, m.MS-hitMS)
	}
	closeBurst()
	if len(diffs) < CompareMinJobs || last.Sub(first) < CompareMinSpread {
		return Comparison{}, false
	}
	slices.Sort(diffs)
	c.CostMS, c.MaxMS, c.Samples = p50(diffs), diffs[medianLimit(len(diffs))-1], len(diffs)
	return c, true
}

// medianLimit returns the rank k (from 1) of the sorted value that is
// above the true median with a confidence of 95 %: the smallest k with
// P(Binomial(n, 0.5) >= k) <= 0.05. n is 5 or more.
func medianLimit(n int) int {
	lg := func(x int) float64 { v, _ := math.Lgamma(float64(x) + 1); return v }
	tail, k := 0.0, n+1
	for k > 1 {
		tail += math.Exp(lg(n) - lg(k-1) - lg(n-k+1) - float64(n)*math.Ln2)
		if tail > 0.05 {
			break
		}
		k--
	}
	return min(k, n)
}
