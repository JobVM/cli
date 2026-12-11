// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package spend

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// slowState is a MemState with a slow write, as GCS. It counts the writes.
type slowState struct {
	provider.MemState
	mu   sync.Mutex
	puts int
	err  error
}

func (s *slowState) Put(ctx context.Context, key string, value []byte, version string) error {
	time.Sleep(5 * time.Millisecond)
	s.mu.Lock()
	s.puts++
	err := s.err
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.MemState.Put(ctx, key, value, version)
}

// TestAddGroupCommit: 200 concurrent adds to one shard make a few
// writes, and the sum is exact.
func TestAddGroupCommit(t *testing.T) {
	st := &slowState{}
	l := &Ledger{Store: st, Env: "production"}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for i := range 200 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Add(context.Background(), now, "acme", 0.5, int64(i*Shards)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if st.puts > 20 {
		t.Errorf("%d writes for 200 adds to one shard, want at most 20", st.puts)
	}
	tot, err := (&Ledger{Store: st, Env: "production"}).Totals(context.Background(), now)
	if err != nil || tot.DayUSD != 100 || tot.Owners["acme"] != 100 {
		t.Fatalf("totals %+v %v, want 100 USD", tot, err)
	}
}

// TestAddGroupCommitError: each add of a failed write gets the error.
func TestAddGroupCommitError(t *testing.T) {
	st := &slowState{err: errors.New("gcs down")}
	l := &Ledger{Store: st, Env: "production"}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	var mu sync.Mutex
	fails := 0
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := l.Add(context.Background(), now, "acme", 1, 0); err != nil {
				mu.Lock()
				fails++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if fails != 20 {
		t.Errorf("%d adds failed, want 20", fails)
	}
}

// BenchmarkAddBurst: 100 concurrent adds over all shards with a 5 ms
// write. It reports the writes of one burst.
func BenchmarkAddBurst(b *testing.B) {
	var puts int
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	for range b.N {
		st := &slowState{}
		l := &Ledger{Store: st, Env: "production"}
		var wg sync.WaitGroup
		for i := range 100 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				l.Add(context.Background(), now, "acme", 0.1, int64(i))
			}()
		}
		wg.Wait()
		puts += st.puts
	}
	b.ReportMetric(float64(puts)/float64(b.N), "writes/burst")
}
