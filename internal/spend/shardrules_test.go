// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package spend

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// noLanes is a store in which no instance can take a lane: only the old
// shard keys answer.
type noLanes struct{ provider.MemState }

func (s *noLanes) lane(key string) bool {
	last := key[strings.LastIndex(key, "/")+1:]
	return strings.HasPrefix(last, "l") || strings.HasPrefix(last, "o")
}

func (s *noLanes) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.lane(key) {
		return nil, "", errors.New("store: no lane")
	}
	return s.MemState.Get(ctx, key)
}

func (s *noLanes) Put(ctx context.Context, key string, v []byte, ver string) error {
	if s.lane(key) {
		return errors.New("store: no lane")
	}
	return s.MemState.Put(ctx, key, v, ver)
}

// TestAddWithNoLane: with no lane, an add goes to a shard key that the
// totals read. A sum on another key does not count for the spend limit.
func TestAddWithNoLane(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	st := &noLanes{}
	l := &Ledger{Store: st}
	// At the same time: each try to take a lane has its own waits.
	var wg sync.WaitGroup
	for id := int64(-Shards); id <= Shards; id++ {
		wg.Go(func() {
			if err := l.Add(ctx, now, "acme", 1, id); err != nil {
				t.Errorf("ID %d: %v", id, err)
			}
		})
	}
	wg.Wait()
	const want = 2*Shards + 1
	// Another instance with the name of the default environment.
	tot, err := (&Ledger{Store: &st.MemState, Env: "production", TTL: -1}).Totals(ctx, now)
	if err != nil || tot.DayUSD != want || tot.MonUSD != want || tot.Owners["acme"] != want {
		t.Errorf("totals %+v %v; want %d", tot, err, want)
	}
}

// panicState is a store whose writes panic when bad is set.
type panicState struct {
	provider.MemState
	bad bool
}

func (s *panicState) Put(ctx context.Context, key string, v []byte, ver string) error {
	if s.bad {
		panic("store: bug")
	}
	return s.MemState.Put(ctx, key, v, ver)
}

// TestAddStorePanic: a panic of the store is an error of the add. The
// process goes on, the cached totals do not count the add, and the next
// add works.
func TestAddStorePanic(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	st := &panicState{}
	l := &Ledger{Store: st, TTL: time.Hour}
	if err := l.Add(ctx, now, "acme", 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Totals(ctx, now); err != nil {
		t.Fatal(err)
	}
	st.bad = true
	if err := l.Add(ctx, now, "acme", 2, 1); err == nil {
		t.Error("no error of the add with the panic")
	}
	st.bad = false
	if err := l.Add(ctx, now, "acme", 4, 1); err != nil {
		t.Errorf("the next add: %v", err)
	}
	if tot, err := l.Totals(ctx, now); err != nil || tot.DayUSD != 5 || tot.MonUSD != 5 || tot.Owners["acme"] != 5 {
		t.Errorf("cached totals %+v %v; want 5", tot, err)
	}
}
