// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package statelane

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

var ctx = context.Background()

// Ten instances join at the same time, all with the same first lane:
// each gets its own lane, and Keys has all of them.
func TestJoinExclusive(t *testing.T) {
	st := &provider.MemState{}
	ls := make([]*Lane, 10)
	keys := make([]string, len(ls))
	var wg sync.WaitGroup
	for i := range ls {
		ls[i] = &Lane{Store: st, Prefix: "usage/production", Want: 5}
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Concurrent callers of one instance share one claim.
			var inner sync.WaitGroup
			var mu sync.Mutex
			for range 3 {
				inner.Add(1)
				go func() {
					defer inner.Done()
					k, err := ls[i].Join(ctx, "2026-11")
					if err != nil {
						t.Error(err)
						return
					}
					mu.Lock()
					defer mu.Unlock()
					if keys[i] != "" && keys[i] != k {
						t.Errorf("instance %d: lanes %s and %s", i, keys[i], k)
					}
					keys[i] = k
				}()
			}
			inner.Wait()
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	all := Keys("usage/production", "2026-11", 0)
	for _, k := range keys {
		if seen[k] {
			t.Errorf("lane %s twice in %v", k, keys)
		}
		seen[k] = true
		if !slices.Contains(all, k) {
			t.Errorf("lane %s is not in Keys", k)
		}
	}
	if len(all) != Lanes {
		t.Errorf("%d keys, want %d", len(all), Lanes)
	}
}

// When the tried lanes are in use, an instance shares a lane. An owner
// mark older than OwnerIdle frees the lane.
func TestJoinFullAndIdle(t *testing.T) {
	st := &provider.MemState{}
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	for i := 1; i <= Lanes; i++ {
		if k, err := (&Lane{Store: st, Prefix: "p", Want: i, Now: clock}).Join(ctx, "x"); err != nil || k != LaneKey("p", "x", i) {
			t.Fatalf("join %d: %s %v", i, k, err)
		}
	}
	k, err := (&Lane{Store: st, Prefix: "p", Want: 7, Now: clock}).Join(ctx, "x")
	if err != nil || k != LaneKey("p", "x", 7) {
		t.Errorf("join with all lanes in use: %s %v, want the shared lane 7", k, err)
	}
	later := func() time.Time { return now.Add(OwnerIdle + time.Minute) }
	l := &Lane{Store: st, Prefix: "p", Want: 9, Now: later}
	if k, err := l.Join(ctx, "x"); err != nil || k != LaneKey("p", "x", 9) {
		t.Errorf("join of an idle lane: %s %v", k, err)
	}
	// The new owner has the mark: a third instance does not take lane 9.
	other := &Lane{Store: st, Prefix: "p", Want: 9, Now: later}
	if k, _ := other.Join(ctx, "x"); k == LaneKey("p", "x", 9) {
		t.Errorf("a third instance took the lane of a new owner")
	}
}

// When the random tries are all in use, the scan finds the one free
// lane.
func TestJoinScan(t *testing.T) {
	for range 20 {
		st := &provider.MemState{}
		for i := 1; i <= Lanes; i++ {
			if i == 17 {
				continue
			}
			if _, err := (&Lane{Store: st, Prefix: "p", Want: i}).Join(ctx, "x"); err != nil {
				t.Fatal(err)
			}
		}
		k, err := (&Lane{Store: st, Prefix: "p", Want: 3, tries: 1}).Join(ctx, "x")
		if err != nil || k != LaneKey("p", "x", 17) {
			t.Fatalf("join: %s %v, want the free lane 17", k, err)
		}
	}
}

// The owner writes its mark again after OwnerRenew, so the lane does not
// become idle while the owner uses it.
func TestJoinRenew(t *testing.T) {
	st := &provider.MemState{}
	var mu sync.Mutex
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	a := &Lane{Store: st, Prefix: "p", Want: 4, Now: clock}
	if _, err := a.Join(ctx, "x"); err != nil {
		t.Fatal(err)
	}
	for range 4 { // 4 x 5 min: longer than OwnerIdle
		mu.Lock()
		now = now.Add(OwnerRenew + time.Second)
		mu.Unlock()
		if _, err := a.Join(ctx, "x"); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(2 * time.Second)
		for {
			a.mu.Lock()
			j := a.periods["x"]
			done := !j.marking && clock().Sub(j.marked) < OwnerRenew
			a.mu.Unlock()
			if done || time.Now().After(deadline) {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	b := &Lane{Store: st, Prefix: "p", Want: 4, Now: clock}
	if k, _ := b.Join(ctx, "x"); k == LaneKey("p", "x", 4) {
		t.Error("another instance took the lane of an active owner")
	}
}

// failStore fails the first n writes.
type failStore struct {
	provider.MemState
	mu sync.Mutex
	n  int
}

func (f *failStore) Put(ctx context.Context, key string, v []byte, ver string) error {
	f.mu.Lock()
	fail := f.n > 0
	f.n--
	f.mu.Unlock()
	if fail {
		return errors.New("HTTP 503")
	}
	return f.MemState.Put(ctx, key, v, ver)
}

// A join tries a write error again. After a failed join (all tries),
// the next call tries again.
func TestJoinRetryAfterError(t *testing.T) {
	one := &failStore{n: 1}
	if k, err := (&Lane{Store: one, Prefix: "p", Want: 2}).Join(ctx, "x"); err != nil || k != LaneKey("p", "x", 2) {
		t.Errorf("join after one error: %s %v", k, err)
	}
	st := &failStore{n: joinTries}
	l := &Lane{Store: st, Prefix: "p", Want: 3}
	if _, err := l.Join(ctx, "x"); err == nil {
		t.Fatal("first join: no error")
	}
	if k, err := l.Join(ctx, "x"); err != nil || k != LaneKey("p", "x", 3) {
		t.Errorf("second join: %s %v", k, err)
	}
}
