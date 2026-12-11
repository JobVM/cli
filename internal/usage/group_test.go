// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/statelane"
	"github.com/jobvm/cli/provider"
)

// slowState is a MemState with a slow write, as GCS. It counts the writes.
type slowState struct {
	provider.MemState
	mu   sync.Mutex
	puts int
}

func (s *slowState) Put(ctx context.Context, key string, value []byte, version string) error {
	time.Sleep(5 * time.Millisecond)
	s.mu.Lock()
	s.puts++
	s.mu.Unlock()
	return s.MemState.Put(ctx, key, value, version)
}

// TestCountGroupCommit: 300 concurrent counts (100 jobs, each 3 times)
// make few writes, count each job once, and give the duplicates.
func TestCountGroupCommit(t *testing.T) {
	st := &slowState{}
	c := &Counter{Store: st, Env: "production"}
	at := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[string]int{}
	for i := range 300 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := c.Count(context.Background(), at, fmt.Sprintf("j%d", i%100), KindVM)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			got[out]++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if got[Counted] != 100 || got[Duplicate] != 200 {
		t.Errorf("results %v, want 100 counted and 200 duplicates", got)
	}
	m, err := ReadMonth(context.Background(), st, "production", "2026-11")
	if err != nil || m.Jobs != 100 || m.Kinds[KindVM] != 100 {
		t.Fatalf("month %+v %v, want 100 jobs", m, err)
	}
	if st.puts > 3*Shards {
		t.Errorf("%d writes, want at most %d", st.puts, 3*Shards)
	}
}

// getCount is a MemState that counts the reads.
type getCount struct {
	provider.MemState
	mu   sync.Mutex
	gets int
}

func (g *getCount) Get(ctx context.Context, key string) ([]byte, string, error) {
	time.Sleep(time.Millisecond)
	g.mu.Lock()
	g.gets++
	g.mu.Unlock()
	return g.MemState.Get(ctx, key)
}

// TestTotalOneRead: 50 concurrent Total calls with no cache read the
// shards once.
func TestTotalOneRead(t *testing.T) {
	st := &getCount{}
	c := &Counter{Store: st, Env: "production"}
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Total(context.Background(), now); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if st.gets != Shards+statelane.Lanes {
		t.Errorf("%d reads, want %d (one read of each shard and lane)", st.gets, Shards+statelane.Lanes)
	}
}
