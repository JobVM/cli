// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cachehealth

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/span30"
)

var t0 = time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)

// op makes a cache.op record.
func op(i int, repo, vm string, r events.Reason, d map[string]any) events.Record {
	return events.Record{Time: t0.Add(time.Duration(i) * 5 * time.Hour), Event: string(events.CacheOp), Reason: string(r), Repo: repo, VM: vm, Details: d}
}

// timelineAt is timeline for a job that ended at minute i.
func timelineAt(i int, repo, vm, job string, sec int) events.Record {
	r := timeline(repo, vm, job, sec)
	r.Time = t0.Add(time.Duration(i) * 4 * time.Hour)
	return r
}

// timeline makes a job.timeline record with a job phase of sec seconds.
func timeline(repo, vm, job string, sec int) events.Record {
	return events.Record{Time: t0, Event: string(events.JobTimeline), Reason: "complete", Repo: repo, VM: vm, Workflow: "ci", JobName: job,
		Details: map[string]any{"phases_ms": map[string]any{"job": float64(sec * 1000)}}}
}

func TestFamily(t *testing.T) {
	for in, want := range map[string]string{
		"bench-py-ARM64-b1-05e6df7e906c3decba377c37548019973f40bf15": "bench-py-ARM64-b1-*",
		"node-cache-Linux-x64-pnpm-9f86d081884c7d65":                 "node-cache-Linux-x64-pnpm-*",
		"build-45246752199": "build-*",
		"deps-linux":        "deps-linux",
		"go-1.26-v2":        "go-1.26-v2",
	} {
		if got := Family(in); got != want {
			t.Errorf("Family(%q) = %q, want %q", in, got, want)
		}
	}
}

func find(rep Report, kind string) *Finding {
	for i := range rep.Findings {
		if rep.Findings[i].Kind == kind {
			return &rep.Findings[i]
		}
	}
	return nil
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

// TestAnalyzeKeyChurn: a key with the commit SHA misses on each run and
// saves each time. The fix and the minutes come from the measured job
// times: misses take 300 s, hits 100 s.
func TestAnalyzeKeyChurn(t *testing.T) {
	var rs, tl []events.Record
	for _, i := range []int{1, 3, 4, 6, 8, 10, 12} {
		vm := fmt.Sprintf("jobvm-%d", i)
		key := fmt.Sprintf("deps-%040x", i+1)
		rs = append(rs, op(i, "acme/web", vm, events.RestoreMiss, map[string]any{"key": key, "version": "v1", "restore_keys": 0.0}),
			op(i, "acme/web", vm, events.Save, map[string]any{"key": key, "version": "v1", "size": float64(100 << 20)}),
			op(i, "acme/web", vm, events.Uploaded, map[string]any{"key": key, "version": "v1", "bytes": float64(100 << 20), "ms": 6000.0}))
		tl = append(tl, timelineAt(i, "acme/web", vm, "build", 300))
	}
	// Six hits between the misses: 100 s.
	for _, i := range []int{0, 2, 5, 7, 9, 11} {
		vm := fmt.Sprintf("jobvm-%d", i)
		key := fmt.Sprintf("deps-%040x", 1)
		rs = append(rs, op(i, "acme/web", vm, events.RestoreHit, map[string]any{"key": key, "matched_key": key, "exact": true, "version": "v1", "restore_keys": 0.0, "size": float64(100 << 20)}),
			op(i, "acme/web", vm, events.Restored, map[string]any{"key": key, "version": "v1", "bytes": float64(100 << 20), "ms": 4000.0}))
		tl = append(tl, timelineAt(i, "acme/web", vm, "build", 100))
	}
	rep := Analyze(append(rs, tl...), span30.Last(t0, 7*24*time.Hour))
	if len(rep.Groups) != 1 {
		t.Fatalf("groups %+v", rep.Groups)
	}
	g := rep.Groups[0]
	if g.Family != "deps-*" || g.Lookups != 13 || g.Hits != 6 || g.Misses != 7 || g.Saves != 7 || g.KeysSaved != 7 ||
		g.RestoreP50MS != 4000 || g.UploadP50MS != 6000 || g.MissCostMS != 200000 || g.BytesRestored != 6*(100<<20) {
		t.Fatalf("group %+v", g)
	}
	if !near(g.HitRate, 6.0/13) {
		t.Errorf("hit rate %v", g.HitRate)
	}
	f := find(rep, KindKeyChurn)
	if f == nil {
		t.Fatalf("no key churn: %+v", rep.Findings)
	}
	// 7 misses x 200 s (the hit jobs include the restore) + 6 extra
	// uploads x 6 s = 1436 s.
	if !near(f.MinutesSaved, 1436.0/60) || f.Basis != BasisMeasured || f.Fix == "" {
		t.Errorf("key churn %+v", f)
	}
	if f := find(rep, KindNoRestoreKeys); f == nil {
		t.Errorf("no restore-keys finding: %+v", rep.Findings)
	}
	if rep.MinutesSaved <= 0 {
		t.Errorf("total %v", rep.MinutesSaved)
	}
}

// TestAnalyzeSwapJobs: after a swap, one VM runs two jobs. The cache.op
// events name the job that runs (jobvm-cache-job), and the miss cost
// counts each job apart. Before, the second job of a VM took the hit or
// miss and the time of the first.
func TestAnalyzeSwapJobs(t *testing.T) {
	var rs []events.Record
	key := "deps-linux"
	add := func(i int, vm, job string, hit bool, sec int) {
		r := events.RestoreMiss
		d := map[string]any{"key": key, "version": "v1", "restore_keys": 0.0}
		if hit {
			r = events.RestoreHit
			d = map[string]any{"key": key, "matched_key": key, "exact": true, "version": "v1", "restore_keys": 0.0, "size": 1.0}
		}
		o := op(i, "acme/web", vm, r, d)
		o.JobID = job
		tl := timelineAt(i, "acme/web", vm, "build", sec)
		tl.JobID = job
		rs = append(rs, o, tl)
	}
	// Five VMs, each with a miss job (300 s) and then a hit job (100 s),
	// after one hit job on another VM.
	add(0, "jobvm-first", "1", true, 100)
	for i := range 5 {
		vm := fmt.Sprintf("jobvm-%d", i)
		add(2*i+1, vm, fmt.Sprint(10+2*i), false, 300)
		add(2*i+2, vm, fmt.Sprint(11+2*i), true, 100)
	}
	rep := Analyze(rs, span30.Last(t0, 7*24*time.Hour))
	if len(rep.Groups) != 1 {
		t.Fatalf("groups %+v", rep.Groups)
	}
	if g := rep.Groups[0]; !g.MissCostKnown || g.MissCostMS != 200000 || rep.Jobs != 11 {
		t.Errorf("group %+v, jobs %d", g, rep.Jobs)
	}
	// Ops without a job ID (an older release): the VM is the unit.
	for i := range rs {
		rs[i].JobID = ""
	}
	if g := Analyze(rs, span30.Last(t0, 7*24*time.Hour)).Groups[0]; g.MissCostKnown {
		t.Errorf("without job IDs: %+v", g)
	}
}

// TestAnalyzeSlowRestore: the restore takes longer than a hit saves (the
// node case of the benchmark: a large store, a short install).
func TestAnalyzeSlowRestore(t *testing.T) {
	var rs []events.Record
	for i := range 6 {
		vm := fmt.Sprintf("jobvm-h%d", i)
		rs = append(rs, op(i, "acme/web", vm, events.RestoreHit, map[string]any{"key": "pnpm-Linux-abcdef123456", "matched_key": "pnpm-Linux-abcdef123456", "exact": true, "version": "v1", "restore_keys": 1.0, "size": float64(2 << 30)}),
			op(i, "acme/web", vm, events.Restored, map[string]any{"key": "pnpm-Linux-abcdef123456", "version": "v1", "bytes": float64(2 << 30), "ms": 30000.0}),
			timelineAt(2*i, "acme/web", vm, "test", 500))
		if i == 5 {
			break // a hit after the last miss
		}
		vm = fmt.Sprintf("jobvm-m%d", i)
		rs = append(rs, op(i, "acme/web", vm, events.RestoreMiss, map[string]any{"key": "pnpm-Linux-abcdef999999", "version": "v1", "restore_keys": 1.0}),
			timelineAt(2*i+1, "acme/web", vm, "test", 520))
	}
	rep := Analyze(rs, span30.Last(t0, 7*24*time.Hour))
	f := find(rep, KindSlowRestore)
	if f == nil {
		t.Fatalf("no slow restore: %+v %+v", rep.Groups, rep.Findings)
	}
	// A hit saves 20 s net for a 30 s restore. Upper bound: 6 hits x 30 s
	// = 3 min, when the restore takes no job time (a sticky disk).
	if !near(f.MinutesSaved, 3) || f.Basis != BasisUpperBound {
		t.Errorf("minutes %v", f.MinutesSaved)
	}
	if find(rep, KindNoRestoreKeys) != nil {
		t.Errorf("restore keys are set: %+v", rep.Findings)
	}
}

// TestAnalyzeNeverHitUnchangedDuplicateRefused covers the other findings.
func TestAnalyzeNeverHitUnchangedDuplicateRefused(t *testing.T) {
	var rs []events.Record
	// never_hit and save_unchanged: the same size saved 4 times, no hit.
	for i := range 4 {
		vm := fmt.Sprintf("jobvm-%d", i)
		key := fmt.Sprintf("lint-%d", 45246752199+i)
		rs = append(rs, op(i, "acme/web", vm, events.RestoreMiss, map[string]any{"key": key, "version": "v1", "restore_keys": 1.0}),
			op(i, "acme/web", vm, events.Save, map[string]any{"key": key, "version": "v1", "size": 5000.0}),
			op(i, "acme/web", vm, events.Uploaded, map[string]any{"key": key, "version": "v1", "bytes": 5000.0, "ms": 3000.0}))
	}
	// duplicate_content: one size and version under 3 keys of 3 families.
	for i, k := range []string{"tools-a", "tools-b", "tools-c"} {
		rs = append(rs, op(10+i, "acme/web", "jobvm-x", events.Save, map[string]any{"key": k, "version": "v9", "size": 777777.0}))
	}
	// save_refused: the write ref refused 2 saves.
	for i := range 2 {
		rs = append(rs, op(20+i, "acme/api", "jobvm-y", events.Denied, map[string]any{"op": "begin", "why": "write_ref", "key": "k", "version": "v1"}))
	}
	rep := Analyze(rs, span30.Last(t0, 7*24*time.Hour))
	for _, k := range []string{KindNeverHit, KindSaveUnchanged, KindDuplicate, KindSaveRefused} {
		f := find(rep, k)
		if f == nil {
			t.Errorf("no %s: %+v", k, rep.Findings)
			continue
		}
		if f.Fix == "" || f.Detail == "" {
			t.Errorf("%s: %+v", k, f)
		}
	}
	if !slices.ContainsFunc(rep.Findings, func(f Finding) bool {
		return f.KeyCount == 3 && len(f.Keys) == 3 && strings.Contains(f.Detail, "(778 kB) and version: tools-a, and 2 more with the same size.")
	}) {
		t.Errorf("no finding of the 3 keys: %+v", rep.Findings)
	}
	// never_hit: 4 uploads x 3 s = 0.2 min.
	if f := find(rep, KindNeverHit); f != nil && !near(f.MinutesSaved, 0.2) {
		t.Errorf("never hit minutes %v", f.MinutesSaved)
	}
	// No job times: no miss cost, so key churn has no measured minutes.
	if f := find(rep, KindKeyChurn); f != nil && f.Basis == BasisMeasured && f.MinutesSaved > 0.2 {
		t.Errorf("key churn without job times: %+v", f)
	}
}

func TestAnalyzeEmpty(t *testing.T) {
	rep := Analyze(nil, span30.Last(t0, time.Hour))
	if len(rep.Groups) != 0 || len(rep.Findings) != 0 || rep.MinutesSaved != 0 {
		t.Errorf("%+v", rep)
	}
}

// The days of a group have the sums of the group.
func TestGroupDays(t *testing.T) {
	until := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	op := func(ago time.Duration, reason string, exact bool) events.Record {
		return events.Record{Time: until.Add(-ago), Event: "cache.op", Reason: reason, Repo: "acme/web", VM: "v",
			Details: map[string]any{"key": "npm-0123456789abcdef", "exact": exact}}
	}
	rep := Analyze([]events.Record{op(time.Hour, "restore_miss", false), op(2*time.Hour, "restore_hit", true), op(13*time.Hour, "restore_hit", false),
		op(14*time.Hour, "save", false), op(50*time.Hour, "save", false)}, span30.Last(until, 14*24*time.Hour))
	want := []DayCount{{Day: "2026-12-22", Lookups: 1, Partial: 1}, {Day: "2026-12-23", Lookups: 2, Hits: 1, Misses: 1}}
	if len(rep.Groups) != 1 || !slices.Equal(rep.Groups[0].Days, want) {
		t.Errorf("%+v", rep.Groups)
	}
}

func TestNotMeasured(t *testing.T) {
	no, yes := Finding{Basis: BasisNoData}, Finding{Basis: BasisUpperBound}
	for _, c := range []struct {
		fs   []Finding
		want bool
	}{{nil, false}, {[]Finding{no}, true}, {[]Finding{no, yes}, false}} {
		if got := (Report{Findings: c.fs}).NotMeasured(); got != c.want {
			t.Errorf("%d findings: %v", len(c.fs), got)
		}
	}
	for b, want := range map[int64]string{1: "1 byte", 999: "999 bytes", 1000: "1 kB", 999_499: "999 kB", 999_999: "1 MB", 999_499_999: "999 MB", 999_999_999: "1 GB", 1_000_000_000: "1 GB", 5000: "5 kB", 210_000_000: "210 MB", 1_200_000_000: "1.2 GB"} {
		if got := size(b); got != want {
			t.Errorf("size(%d) = %q, want %q", b, got, want)
		}
	}
}
