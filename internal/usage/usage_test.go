// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/filestate"
)

var ctx = context.Background()

func count(t *testing.T, c *Counter, at time.Time, key string) string {
	t.Helper()
	out, err := c.Count(ctx, at, key, KindVM)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMonthBoundaryUTC(t *testing.T) {
	c := &Counter{Store: &provider.MemState{}, TTL: -1}
	// The last second of November in UTC. In UTC+2 it is already December.
	last := time.Date(2026, 12, 1, 1, 59, 59, 0, time.FixedZone("UTC+2", 2*3600))
	first := last.Add(time.Second)
	if Month(last) != "2026-11" || Month(first) != "2026-12" {
		t.Fatalf("months %s %s", Month(last), Month(first))
	}
	count(t, c, last, "j1")
	count(t, c, first, "j2")
	count(t, c, first, "j3")
	for month, want := range map[string]int64{"2026-11": 1, "2026-12": 2} {
		m, err := ReadMonth(ctx, c.Store, "", month)
		if err != nil || m.Jobs != want {
			t.Errorf("%s: %+v %v, want %d", month, m, err, want)
		}
	}
	if n, _ := c.Total(ctx, first); n != 2 {
		t.Errorf("total of December %d", n)
	}
	if n, _ := c.Total(ctx, last); n != 1 {
		t.Errorf("total of November %d", n)
	}
	// The year boundary.
	if Month(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC).Add(-time.Nanosecond)) != "2026-12" {
		t.Error("year boundary")
	}
}

// The counts are in the store: a new counter (a restart or a redeploy)
// sees them. FileState is the home-lab store; GCS has the same port.
func TestRestartPersistence(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	c1 := &Counter{Store: &filestate.FileState{Dir: dir}, Env: "prod"}
	for i := range 7 {
		count(t, c1, now, fmt.Sprintf("j%d", i))
	}
	if n, _ := c1.Total(ctx, now); n != 7 {
		t.Fatalf("total %d", n)
	}
	// The restart: a new process with a new store client on the same folder.
	c2 := &Counter{Store: &filestate.FileState{Dir: dir}, Env: "prod"}
	if n, err := c2.Total(ctx, now); err != nil || n != 7 {
		t.Fatalf("after the restart: %d %v", n, err)
	}
	// A relaunch of a job that counted before the restart does not count again.
	if out := count(t, c2, now, "j3"); out != Duplicate {
		t.Errorf("relaunch after the restart: %s", out)
	}
	count(t, c2, now, "j99")
	r, err := BuildReport(ctx, &filestate.FileState{Dir: dir}, "prod", 0, 13, now)
	if err != nil || r.Jobs != 8 || len(r.Months) != 13 || r.Months[0].Month != "2026-11" || r.Months[12].Month != "2025-11" {
		t.Fatalf("report %+v %v", r, err)
	}
	// Another env has its own counts.
	if n, _ := (&Counter{Store: &filestate.FileState{Dir: dir}, Env: "byo"}).Total(ctx, now); n != 0 {
		t.Errorf("env byo: %d", n)
	}
}

// Several controller instances count at the same time on one store. No
// count gets lost, and a job counts once.
func TestConcurrentCounts(t *testing.T) {
	st := &provider.MemState{}
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	const instances, jobs = 4, 300
	var wg sync.WaitGroup
	var mu sync.Mutex
	outs := map[string]int{}
	for i := range instances {
		c := &Counter{Store: st, TTL: -1} // one counter for each instance
		for j := range jobs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// Each instance gets each job: a retry or a relaunch on
				// another instance.
				out, err := c.Count(ctx, now, fmt.Sprintf("j%d", j), KindVM)
				if err != nil {
					t.Errorf("instance %d job %d: %v", i, j, err)
				}
				mu.Lock()
				outs[out]++
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	m, err := ReadMonth(ctx, st, "", "2026-11")
	if err != nil || m.Jobs != jobs || m.Kinds[KindVM] != jobs {
		t.Fatalf("month %+v %v; want %d", m, err, jobs)
	}
	if outs[Counted] != jobs || outs[Duplicate] != jobs*(instances-1) {
		t.Errorf("outcomes %v", outs)
	}
}

// TestLongJobCountsOnce: the job-end count of a job finds its start
// count after 10,000 counts of other jobs (R-ST-3; the window was 4096
// keys).
func TestLongJobCountsOnce(t *testing.T) {
	c := &Counter{Store: &provider.MemState{}, TTL: -1}
	now := time.Now()
	if out, err := c.Count(ctx, now, "j99000000001", KindVM); out != Counted || err != nil {
		t.Fatalf("start: %s %v", out, err)
	}
	for i := range 10000 {
		count(t, c, now, fmt.Sprintf("j%d", 10000000000+i))
	}
	if out, err := c.Count(ctx, now, "j99000000001", KindVM); out != Duplicate || err != nil {
		t.Errorf("end: %s %v, want %s", out, err, Duplicate)
	}
	if n, _ := c.Total(ctx, now); n != 10001 {
		t.Errorf("total %d", n)
	}
}

func TestRecentKeysAreBounded(t *testing.T) {
	st := &provider.MemState{}
	c := &Counter{Store: st, TTL: -1}
	now := time.Now()
	for i := range Shards * RecentPerShard * 2 {
		count(t, c, now, fmt.Sprintf("j%d", i))
	}
	for i := range Shards {
		b, _, _ := st.Get(ctx, c.ShardKey(Month(now), i))
		if d := decodeShard(b); len(d.Recent) > RecentPerShard {
			t.Fatalf("shard %d keeps %d keys", i, len(d.Recent))
		}
	}
	if n, _ := c.Total(ctx, now); n != Shards*RecentPerShard*2 {
		t.Errorf("total %d", n)
	}
}

func TestCrossedAndWarnOnce(t *testing.T) {
	for _, c := range []struct {
		n, limit int64
		want     string
	}{
		{0, 0, "[]"}, {1000, 0, "[]"}, {79, 100, "[]"}, {80, 100, "[80]"}, {99, 100, "[80]"}, {100, 100, "[80 100]"}, {500, 100, "[80 100]"},
		{39_999, 50_000, "[]"}, {40_000, 50_000, "[80]"},
	} {
		if got := fmt.Sprint(Crossed(c.n, c.limit)); got != c.want {
			t.Errorf("Crossed(%d, %d) = %s, want %s", c.n, c.limit, got, c.want)
		}
	}
	st := &provider.MemState{}
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	a, b := &Counter{Store: st}, &Counter{Store: st}
	var firsts int
	for range 3 {
		for _, c := range []*Counter{a, b} {
			first, err := c.WarnOnce(ctx, "jobs-80", now)
			if err != nil {
				t.Fatal(err)
			}
			if first {
				firsts++
			}
		}
	}
	if firsts != 1 {
		t.Errorf("first %d times, want 1", firsts)
	}
	// The next month warns again.
	if first, _ := b.WarnOnce(ctx, "jobs-80", now.AddDate(0, 1, 0)); !first {
		t.Error("no warning in the next month")
	}
}

func TestReportAndTiers(t *testing.T) {
	for _, c := range []struct {
		jobs int64
		max  int64
	}{{0, 50_000}, {50_000, 50_000}, {50_001, 200_000}, {500_000, 500_000}, {500_001, 0}} {
		if got := TierFor(c.jobs); got.Max != c.max {
			t.Errorf("TierFor(%d) = %+v", c.jobs, got)
		}
	}
	st := &provider.MemState{}
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	c := &Counter{Store: st, TTL: -1}
	for i := range 9 {
		count(t, c, now, fmt.Sprintf("j%d", i))
	}
	for i := range 4 {
		count(t, c, now.AddDate(0, -1, 0), fmt.Sprintf("k%d", i))
	}
	r, err := BuildReport(ctx, st, "", 10, 3, now)
	if err != nil {
		t.Fatal(err)
	}
	if r.Jobs != 9 || r.Level != LevelWarning || r.Percent != 90 || len(r.Months) != 3 || r.Months[1].Jobs != 4 || r.Peak.Month != "2026-11" {
		t.Fatalf("report %+v", r)
	}
	if got := r.Summary(); got != "9 of 10 jobs in 2026-11 (UTC): 90.0% of the limit" {
		t.Errorf("summary %q", got)
	}
	if r, _ := BuildReport(ctx, st, "", 9, 1, now); r.Level != LevelOver {
		t.Errorf("level %s", r.Level)
	}
	if r, _ := BuildReport(ctx, st, "", 0, 1, now); r.Level != LevelOK || r.Percent != 0 {
		t.Errorf("no limit: %+v", r)
	}
}
