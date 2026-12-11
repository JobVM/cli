// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package spend

import (
	"context"
	"errors"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

var ownerMark = regexp.MustCompile(`/o[0-9]{2,}$`)

// conflictState is a MemState with a slow write that counts the version
// conflicts of each key (GCS answers HTTP 429 to a second writer of one
// object in a second).
type conflictState struct {
	provider.MemState
	mu        sync.Mutex
	conflicts map[string]int
}

func (s *conflictState) Put(ctx context.Context, key string, value []byte, version string) error {
	time.Sleep(2 * time.Millisecond)
	err := s.MemState.Put(ctx, key, value, version)
	if errors.Is(err, provider.ErrStateConflict) {
		s.mu.Lock()
		if s.conflicts == nil {
			s.conflicts = map[string]int{}
		}
		s.conflicts[key]++
		s.mu.Unlock()
	}
	return err
}

// TestAddLanesTwoInstances and TestAddLanesTenInstances: adds on several
// instances of one store. Each instance writes its own lane key (no
// version conflict on a lane key), no add is lost, and the totals also
// sum a shard of the old layout.
func TestAddLanesTwoInstances(t *testing.T) { testAddLanes(t, 2) }

func TestAddLanesTenInstances(t *testing.T) { testAddLanes(t, 10) }

func testAddLanes(t *testing.T, n int) {
	st := &conflictState{}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	// A sum of the old layout (before the lanes).
	if err := st.MemState.Put(context.Background(), (&Ledger{Env: "production"}).ShardKey("2026-11", 3),
		[]byte(`{"days":{"27":10},"owners":{"acme":10}}`), ""); err != nil {
		t.Fatal(err)
	}
	ls := make([]*Ledger, n)
	for i := range ls {
		ls[i] = &Ledger{Store: st, Env: "production", Lane: 1 + i}
	}
	var wg sync.WaitGroup
	for i := range 400 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ls[i%n].Add(context.Background(), now, "acme", 0.25, int64(i)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for k, c := range st.conflicts {
		if !ownerMark.MatchString(k) {
			t.Errorf("%d version conflicts on %s, want 0", c, k)
		}
	}
	tot, err := (&Ledger{Store: st, Env: "production"}).Totals(context.Background(), now)
	if err != nil || tot.DayUSD != 110 || tot.MonUSD != 110 || tot.Owners["acme"] != 110 {
		t.Fatalf("totals %+v %v, want 110 USD", tot, err)
	}
}
