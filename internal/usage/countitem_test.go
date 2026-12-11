// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/statelane"
	"github.com/jobvm/cli/provider"
)

// itemStore is a MemState with item keys (as GCS) and a slow write. It
// counts the writes and the version conflicts by key class, and it can
// fail the writes of one key class.
type itemStore struct {
	provider.MemState
	mu        sync.Mutex
	puts      map[string]int
	conflicts map[string]int
	failPut   func(key string) error
}

func (s *itemStore) ItemKeys() bool { return true }

func keyClass(key string) string {
	switch {
	case strings.HasPrefix(key, ClaimKeysPrefix):
		return "item"
	case ownerMark.MatchString(key):
		return "owner"
	case strings.Contains(key, "/l"):
		return "lane"
	}
	return "shard"
}

var ownerMark = regexp.MustCompile(`/o[0-9]{2,}$`)

func (s *itemStore) Put(ctx context.Context, key string, value []byte, version string) error {
	time.Sleep(2 * time.Millisecond)
	s.mu.Lock()
	if s.puts == nil {
		s.puts, s.conflicts = map[string]int{}, map[string]int{}
	}
	s.puts[keyClass(key)]++
	fail := s.failPut
	s.mu.Unlock()
	if fail != nil {
		if err := fail(key); err != nil {
			return err
		}
	}
	err := s.MemState.Put(ctx, key, value, version)
	if errors.Is(err, provider.ErrStateConflict) {
		s.mu.Lock()
		s.conflicts[keyClass(key)]++
		s.mu.Unlock()
	}
	return err
}

func (s *itemStore) stats() (puts, conflicts map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps(s.puts), maps(s.conflicts)
}

func maps(m map[string]int) map[string]int {
	out := map[string]int{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

var itemAt = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func monthJobs(t *testing.T, st provider.StateStore) int64 {
	t.Helper()
	m, err := ReadMonth(ctx, st, "production", "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	return m.Jobs
}

// countServers runs counts of jobs on n counters (instances) of one
// store: each job is counted reps times, on random counters, at the
// same time. It returns the counters and the Counted results of each
// counter.
func countServers(t *testing.T, n, jobs, reps int) (*itemStore, []*Counter, map[string]int, []int64) {
	t.Helper()
	st := &itemStore{}
	cs := make([]*Counter, n)
	for i := range cs {
		cs[i] = &Counter{Store: st, Env: "production", TTL: -1, Lane: i + 1}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[string]int{}
	won := make([]int64, n)
	for j := range jobs {
		for range reps {
			wg.Add(1)
			go func() {
				defer wg.Done()
				i := rand.IntN(n)
				out, err := cs[i].Count(ctx, itemAt, fmt.Sprintf("j%d", j), KindVM)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				got[out]++
				if out == Counted {
					won[i]++
				}
				mu.Unlock()
			}()
		}
	}
	wg.Wait()
	for _, c := range cs {
		c.WaitMarks()
	}
	return st, cs, got, won
}

// checkLanes checks that each counter has its own lane, and that the
// lane key of each counter has exactly its Counted jobs. A counter with
// no Counted job has no lane key value. In a burst, the claims of all
// jobs can go to the counters that joined first: a counter can then
// count no job. The old check wanted one lane key value for each
// counter: it failed in 7 of 28 bursts of 10 counters under -race on a
// busy host ("9 lane keys with a value, want 10").
func checkLanes(t *testing.T, st provider.StateStore, cs []*Counter, won []int64) {
	t.Helper()
	mine := map[string]int{}
	for i, c := range cs {
		lane, err := c.lanes().Join(ctx, "2026-11")
		if err != nil {
			t.Fatal(err)
		}
		if j, ok := mine[lane]; ok {
			t.Errorf("counters %d and %d share the lane key %s", j, i, lane)
		}
		mine[lane] = i
		b, _, err := st.Get(ctx, lane)
		if err != nil {
			t.Fatal(err)
		}
		if b == nil && won[i] != 0 {
			t.Errorf("counter %d: %d counted, but its lane key %s has no value", i, won[i], lane)
		}
		if d := decodeShard(b); d.Jobs != won[i] {
			t.Errorf("counter %d: lane key %s has %d jobs, want %d", i, lane, d.Jobs, won[i])
		}
	}
	for _, k := range statelane.Keys("usage/production", "2026-11", statelane.Lanes) {
		if _, ok := mine[k]; ok {
			continue
		}
		if b, _, _ := st.Get(ctx, k); b != nil {
			t.Errorf("lane key %s of no counter has a value", k)
		}
	}
}

// TestCountItemTwoInstances and TestCountItemTenInstances: each job
// counts exactly once, and the lane keys have no second writer (no
// version conflict: GCS would answer HTTP 429 to a second writer).
func TestCountItemTwoInstances(t *testing.T) { testCountItemInstances(t, 2) }

func TestCountItemTenInstances(t *testing.T) { testCountItemInstances(t, 10) }

func testCountItemInstances(t *testing.T, n int) {
	const jobs, reps = 200, 3
	st, cs, got, won := countServers(t, n, jobs, reps)
	if got[Counted] != jobs || got[Duplicate] != jobs*(reps-1) || got[Failed] != 0 {
		t.Errorf("results %v, want %d counted and %d duplicates", got, jobs, jobs*(reps-1))
	}
	if j := monthJobs(t, st); j != jobs {
		t.Errorf("month count %d, want %d", j, jobs)
	}
	puts, conflicts := st.stats()
	if conflicts["lane"] != 0 {
		t.Errorf("%d version conflicts on the lane keys, want 0", conflicts["lane"])
	}
	if puts["shard"] != 0 {
		t.Errorf("%d writes of the old shards, want 0", puts["shard"])
	}
	// One claim and one done mark for each job; the other callers read.
	if puts["item"] < 2*jobs || puts["item"] > 2*jobs+conflicts["item"] {
		t.Errorf("%d item writes (%d conflicts), want %d", puts["item"], conflicts["item"], 2*jobs)
	}
	checkLanes(t, st, cs, won)
}

// A counter that counts no job (all its counts are duplicates) has no
// lane key value, and the month count stays right. The burst test can
// get this by chance (checkLanes); this test makes it every time.
func TestCountItemIdleInstance(t *testing.T) {
	st := &itemStore{}
	a := &Counter{Store: st, Env: "production", TTL: -1, Lane: 1}
	b := &Counter{Store: st, Env: "production", TTL: -1, Lane: 2}
	const jobs = 2
	for j := range jobs {
		if out := count(t, a, itemAt, fmt.Sprintf("j%d", j)); out != Counted {
			t.Fatalf("first count of j%d: %s, want %s", j, out, Counted)
		}
	}
	for j := range jobs {
		if out := count(t, b, itemAt, fmt.Sprintf("j%d", j)); out != Duplicate {
			t.Errorf("second count of j%d: %s, want %s", j, out, Duplicate)
		}
	}
	a.WaitMarks()
	b.WaitMarks()
	if j := monthJobs(t, st); j != jobs {
		t.Errorf("month count %d, want %d", j, jobs)
	}
	checkLanes(t, st, []*Counter{a, b}, []int64{jobs, 0})
}

func claimOf(t *testing.T, st provider.StateStore, c *Counter, job string) claimItem {
	t.Helper()
	b, _, err := st.Get(ctx, c.ItemKey("2026-11", job))
	if err != nil {
		t.Fatal(err)
	}
	var it claimItem
	if b != nil {
		if err := json.Unmarshal(b, &it); err != nil {
			t.Fatal(err)
		}
	}
	return it
}

// A crash after the claim, before the lane write: a second count within
// the lease gives Duplicate (the count of the claim runs). After the
// lease, the next count takes the claim and counts the job once.
func TestCountItemCrashAfterClaim(t *testing.T) {
	st := &itemStore{}
	a := &Counter{Store: st, Env: "production", TTL: -1, Lane: 1}
	b := &Counter{Store: st, Env: "production", TTL: -1, Lane: 2}
	lane, err := a.lanes().Join(ctx, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	put := func(job string, age time.Duration) {
		v, _ := json.Marshal(claimItem{Claim: claimToken(time.Now().Add(-age)), Lane: lane})
		if err := st.MemState.Put(ctx, a.ItemKey("2026-11", job), v, ""); err != nil {
			t.Fatal(err)
		}
	}
	put("j7", 5*time.Second)
	if out := count(t, b, itemAt, "j7"); out != Duplicate {
		t.Errorf("count within the lease: %s, want %s", out, Duplicate)
	}
	if j := monthJobs(t, st); j != 0 {
		t.Errorf("month count %d, want 0", j)
	}
	put("j70", 2*claimLease)
	if out := count(t, b, itemAt, "j70"); out != Counted {
		t.Errorf("count after the lease: %s, want %s", out, Counted)
	}
	b.WaitMarks()
	if out := count(t, a, itemAt, "j70"); out != Duplicate {
		t.Errorf("third count: %s, want %s", out, Duplicate)
	}
	if j := monthJobs(t, st); j != 1 {
		t.Errorf("month count %d, want 1", j)
	}
	if it := claimOf(t, st, b, "j70"); it.Done == 0 {
		t.Errorf("claim %+v, want a done mark", it)
	}
}

// A crash after the lane write, before the done mark: the next count
// after the lease finds the job key in the lane of the claim and does
// not count again.
func TestCountItemCrashAfterLane(t *testing.T) {
	st := &itemStore{}
	a := &Counter{Store: st, Env: "production", TTL: -1, Lane: 1}
	b := &Counter{Store: st, Env: "production", TTL: -1, Lane: 2}
	lane, err := a.lanes().Join(ctx, "2026-11")
	if err != nil {
		t.Fatal(err)
	}
	if dup, err := a.add(ctx, lane, "2026-11", "j8", KindVM, RecentPerLane); dup || err != nil {
		t.Fatalf("lane write: %v %v", dup, err)
	}
	old := claimToken(time.Now().Add(-2 * claimLease))
	v, _ := json.Marshal(claimItem{Claim: old, Lane: lane})
	if err := st.MemState.Put(ctx, a.ItemKey("2026-11", "j8"), v, ""); err != nil {
		t.Fatal(err)
	}
	if out := count(t, b, itemAt, "j8"); out != Duplicate {
		t.Errorf("count after the crash: %s, want %s", out, Duplicate)
	}
	b.WaitMarks()
	if j := monthJobs(t, st); j != 1 {
		t.Errorf("month count %d, want 1", j)
	}
	if it := claimOf(t, st, b, "j8"); it.Done == 0 {
		t.Errorf("claim %+v, want a done mark", it)
	}
}

// A lane write error: the count fails, and the claim stays open. A count
// after the lease counts the job once.
func TestCountItemLaneError(t *testing.T) {
	st := &itemStore{}
	st.failPut = func(key string) error {
		if keyClass(key) == "lane" {
			return errors.New("HTTP 503")
		}
		return nil
	}
	a := &Counter{Store: st, Env: "production", TTL: -1, Lane: 1, Timeout: time.Second}
	if out, err := a.Count(ctx, itemAt, "j9", KindVM); out != Failed || err == nil {
		t.Fatalf("count with a lane error: %s %v, want %s and an error", out, err, Failed)
	}
	it := claimOf(t, st, a, "j9")
	if it.Claim == 0 || it.Done != 0 {
		t.Fatalf("claim %+v, want an open claim", it)
	}
	st.mu.Lock()
	st.failPut = nil
	st.mu.Unlock()
	// The lease ends: make the claim old.
	it.Claim = claimToken(time.Now().Add(-2 * claimLease))
	v, _ := json.Marshal(it)
	_, ver, _ := st.Get(ctx, a.ItemKey("2026-11", "j9"))
	if err := st.MemState.Put(ctx, a.ItemKey("2026-11", "j9"), v, ver); err != nil {
		t.Fatal(err)
	}
	b := &Counter{Store: st, Env: "production", TTL: -1, Lane: 2}
	if out := count(t, b, itemAt, "j9"); out != Counted {
		t.Errorf("count after the lease: %s, want %s", out, Counted)
	}
	b.WaitMarks()
	if j := monthJobs(t, st); j != 1 {
		t.Errorf("month count %d, want 1", j)
	}
}

// The migration: a job that counted in an old shard does not count
// again, and the month count sums the old shards and the lanes.
func TestCountItemOldShard(t *testing.T) {
	st := &itemStore{}
	old := &Counter{Store: &st.MemState, Env: "production", TTL: -1} // no item keys: the old layout
	count(t, old, itemAt, "j1")
	count(t, old, itemAt, "j2")
	c := &Counter{Store: st, Env: "production", TTL: -1, Lane: 3}
	if out := count(t, c, itemAt, "j1"); out != Duplicate {
		t.Errorf("job of the old shard: %s, want %s", out, Duplicate)
	}
	if out := count(t, c, itemAt, "j3"); out != Counted {
		t.Errorf("new job: %s, want %s", out, Counted)
	}
	c.WaitMarks()
	if j := monthJobs(t, st); j != 3 {
		t.Errorf("month count %d, want 3", j)
	}
	if n, err := c.Total(ctx, itemAt); err != nil || n != 3 {
		t.Errorf("total %d %v, want 3", n, err)
	}
}

// A runner name with other characters gets a hashed claim key.
func TestItemKeySafe(t *testing.T) {
	c := &Counter{Env: "production"}
	if k := c.ItemKey("2026-11", "j42"); k != "claims/usage/production/2026-11/j42" {
		t.Errorf("key %s", k)
	}
	a, b := c.ItemKey("2026-11", "rMy_Runner"), c.ItemKey("2026-11", "rmy-runner")
	if a == b || !strings.HasPrefix(a, "claims/usage/production/2026-11/h") {
		t.Errorf("keys %s %s", a, b)
	}
}
