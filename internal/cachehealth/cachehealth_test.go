// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cachehealth

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

var t0 = time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)

// op makes a cache.op record.
func op(i int, repo, vm string, r events.Reason, d map[string]any) events.Record {
	return events.Record{Time: t0.Add(time.Duration(i) * time.Minute), Event: string(events.CacheOp), Reason: string(r), Repo: repo, VM: vm, Details: d}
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
	for i := range 6 {
		vm := fmt.Sprintf("jobvm-%d", i)
		key := fmt.Sprintf("deps-%040x", i+1)
		rs = append(rs, op(i, "acme/web", vm, events.RestoreMiss, map[string]any{"key": key, "version": "v1", "restore_keys": 0.0}),
			op(i, "acme/web", vm, events.Save, map[string]any{"key": key, "version": "v1", "size": float64(100 << 20)}),
			op(i, "acme/web", vm, events.Uploaded, map[string]any{"key": key, "version": "v1", "bytes": float64(100 << 20), "ms": 6000.0}))
		tl = append(tl, timeline("acme/web", vm, "build", 300))
	}
	// Two hits of another job of the same group: 100 s.
	for i := 6; i < 9; i++ {
		vm := fmt.Sprintf("jobvm-%d", i)
		key := fmt.Sprintf("deps-%040x", 1)
		rs = append(rs, op(i, "acme/web", vm, events.RestoreHit, map[string]any{"key": key, "matched_key": key, "exact": true, "version": "v1", "restore_keys": 0.0, "size": float64(100 << 20)}),
			op(i, "acme/web", vm, events.Restored, map[string]any{"key": key, "version": "v1", "bytes": float64(100 << 20), "ms": 4000.0}))
		tl = append(tl, timeline("acme/web", vm, "build", 100))
	}
	rep := Analyze(append(rs, tl...), 7*24*time.Hour)
	if len(rep.Groups) != 1 {
		t.Fatalf("groups %+v", rep.Groups)
	}
	g := rep.Groups[0]
	if g.Family != "deps-*" || g.Lookups != 9 || g.Hits != 3 || g.Misses != 6 || g.Saves != 6 || g.KeysSaved != 6 ||
		g.RestoreP50MS != 4000 || g.UploadP50MS != 6000 || g.MissCostMS != 200000 || g.BytesRestored != 3*(100<<20) {
		t.Fatalf("group %+v", g)
	}
	if !near(g.HitRate, 1.0/3) {
		t.Errorf("hit rate %v", g.HitRate)
	}
	f := find(rep, KindKeyChurn)
	if f == nil {
		t.Fatalf("no key churn: %+v", rep.Findings)
	}
	// 6 misses x 200 s (the hit jobs include the restore) + 5 extra
	// uploads x 6 s = 1230 s = 20.5 min.
	if !near(f.MinutesSaved, 20.5) || f.Basis != BasisMeasured || f.Fix == "" {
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
		tl := timeline("acme/web", vm, "build", sec)
		tl.JobID = job
		rs = append(rs, o, tl)
	}
	// Two VMs, each with a miss job (300 s) and then a hit job (100 s).
	add(0, "jobvm-a", "11", false, 300)
	add(1, "jobvm-a", "12", true, 100)
	add(2, "jobvm-b", "21", false, 300)
	add(3, "jobvm-b", "22", true, 100)
	rep := Analyze(rs, 7*24*time.Hour)
	if len(rep.Groups) != 1 {
		t.Fatalf("groups %+v", rep.Groups)
	}
	if g := rep.Groups[0]; !g.MissCostKnown || g.MissCostMS != 200000 || rep.Jobs != 4 {
		t.Errorf("group %+v, jobs %d", g, rep.Jobs)
	}
	// Ops without a job ID (an older release): the VM is the unit.
	for i := range rs {
		rs[i].JobID = ""
	}
	if g := Analyze(rs, 7*24*time.Hour).Groups[0]; g.MissCostKnown {
		t.Errorf("without job IDs: %+v", g)
	}
}

// TestAnalyzeSlowRestore: the restore takes longer than a hit saves (the
// node case of the benchmark: a large store, a short install).
func TestAnalyzeSlowRestore(t *testing.T) {
	var rs []events.Record
	for i := range 4 {
		vm := fmt.Sprintf("jobvm-h%d", i)
		rs = append(rs, op(i, "acme/web", vm, events.RestoreHit, map[string]any{"key": "pnpm-Linux-abcdef123456", "matched_key": "pnpm-Linux-abcdef123456", "exact": true, "version": "v1", "restore_keys": 1.0, "size": float64(2 << 30)}),
			op(i, "acme/web", vm, events.Restored, map[string]any{"key": "pnpm-Linux-abcdef123456", "version": "v1", "bytes": float64(2 << 30), "ms": 30000.0}),
			timeline("acme/web", vm, "test", 500))
		vm = fmt.Sprintf("jobvm-m%d", i)
		rs = append(rs, op(i, "acme/web", vm, events.RestoreMiss, map[string]any{"key": "pnpm-Linux-abcdef999999", "version": "v1", "restore_keys": 1.0}),
			timeline("acme/web", vm, "test", 520))
	}
	rep := Analyze(rs, 7*24*time.Hour)
	f := find(rep, KindSlowRestore)
	if f == nil {
		t.Fatalf("no slow restore: %+v %+v", rep.Groups, rep.Findings)
	}
	// A hit saves 20 s net for a 30 s restore. Upper bound: 4 hits x 30 s
	// = 2 min, when the restore takes no job time (a sticky disk).
	if !near(f.MinutesSaved, 2) || f.Basis != BasisUpperBound {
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
	rep := Analyze(rs, 7*24*time.Hour)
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
	rep := Analyze(nil, time.Hour)
	if len(rep.Groups) != 0 || len(rep.Findings) != 0 || rep.MinutesSaved != 0 {
		t.Errorf("%+v", rep)
	}
}
