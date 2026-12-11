// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/statelane"
	"github.com/jobvm/cli/provider"
)

// gateState is a MemState. A read of a key of a month in gates waits
// until the channel of that month is closed. It counts the reads by month.
type gateState struct {
	provider.MemState
	gates map[string]chan struct{}
	mu    sync.Mutex
	gets  map[string]int
}

func (g *gateState) Get(ctx context.Context, key string) ([]byte, string, error) {
	for m, ch := range g.gates {
		if strings.Contains(key, "/"+m+"/") {
			g.mu.Lock()
			g.gets[m]++
			g.mu.Unlock()
			<-ch
		}
	}
	return g.MemState.Get(ctx, key)
}

func (g *gateState) count(m string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.gets[m]
}

// TestTotalOldMonthKeepsNewRead: at a month change, the end of a read of
// the old month must not clear the mark of the read of the new month.
// Before the fix, the next caller of the new month read all shards again.
func TestTotalOldMonthKeepsNewRead(t *testing.T) {
	st := &gateState{
		gates: map[string]chan struct{}{"2026-11": make(chan struct{}), "2026-12": make(chan struct{})},
		gets:  map[string]int{},
	}
	c := &Counter{Store: st, Env: "production"}
	nov := time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC)
	dec := time.Date(2026, 12, 1, 0, 0, 1, 0, time.UTC)
	keys := Shards + statelane.Lanes
	wait := func(m string, n int) {
		t.Helper()
		end := time.Now().Add(5 * time.Second)
		for st.count(m) < n {
			if time.Now().After(end) {
				t.Fatalf("month %s: %d reads started, want %d", m, st.count(m), n)
			}
			time.Sleep(time.Millisecond)
		}
	}
	var wg sync.WaitGroup
	total := func(at time.Time) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.Total(context.Background(), at); err != nil {
				t.Error(err)
			}
		}()
	}
	total(nov)
	wait("2026-11", 1)
	total(dec)
	wait("2026-12", 1)
	// The read of November ends while the read of December runs.
	close(st.gates["2026-11"])
	wait("2026-11", keys)
	// Let the November read finish its bookkeeping.
	end := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		done := c.month == "2026-11"
		c.mu.Unlock()
		if done || time.Now().After(end) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	total(dec) // must wait for the read of December that runs
	time.Sleep(50 * time.Millisecond)
	close(st.gates["2026-12"])
	wg.Wait()
	if n := st.count("2026-12"); n != keys {
		t.Errorf("December: %d reads, want %d (one read of each shard and lane)", n, keys)
	}
}
