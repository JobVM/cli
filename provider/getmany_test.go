// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// slowGetState counts the Get calls at the same time. hold: when it is
// more than 0, the first Get calls wait until hold Get calls are in
// progress at the same time (or until holdLimit). After that, no Get waits.
type slowGetState struct {
	MemState
	mu       sync.Mutex
	now, max int
	fail     string
	panicKey string
	hold     int
	all      chan struct{} // closed when hold Get calls are in progress
}

// holdLimit is the longest time that a Get waits for the other Get calls.
// It is long because a loaded host can stop a goroutine for seconds.
const holdLimit = 30 * time.Second

func (s *slowGetState) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.now++
	s.max = max(s.max, s.now)
	if s.hold > 0 && s.now == s.hold {
		close(s.all)
		s.hold = 0
	}
	all := s.all
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.now--; s.mu.Unlock() }()
	if all != nil {
		select {
		case <-all:
		case <-time.After(holdLimit):
		}
	}
	// A short sleep makes the calls overlap, so the test also sees a
	// GetMany that starts more than parallel calls at the same time.
	time.Sleep(time.Millisecond)
	if key == s.panicKey {
		panic("boom")
	}
	if key == s.fail {
		return nil, "", errors.New("gcs down")
	}
	return s.MemState.Get(ctx, key)
}

// R6 (docs/research/scalability-2026-11.md): GetMany reads in parallel
// with a bound, keeps the order of the keys, and gives each key its own
// error. A panic of the store becomes an error.
func TestGetMany(t *testing.T) {
	ctx := context.Background()
	// The first Get calls wait until 2 are in progress. A GetMany that
	// reads one key after the other does not get there, and the test
	// fails after holdLimit. The test does not measure a duration.
	st := &slowGetState{fail: "k7", panicKey: "k9", hold: 2, all: make(chan struct{})}
	keys := make([]string, 32)
	for i := range keys {
		keys[i] = fmt.Sprintf("k%d", i)
		if err := st.MemState.Put(ctx, keys[i], []byte(keys[i]), ""); err != nil {
			t.Fatal(err)
		}
	}
	vals, errs := GetMany(ctx, st, keys, 8)
	if st.max > 8 || st.max < 2 {
		t.Errorf("%d reads at the same time, want 2 to 8", st.max)
	}
	for i, k := range keys {
		switch k {
		case "k7", "k9":
			if errs[i] == nil {
				t.Errorf("%s: no error", k)
			}
		default:
			if errs[i] != nil || string(vals[i]) != k {
				t.Errorf("%s: %q %v", k, vals[i], errs[i])
			}
		}
	}
	// 1: one after the other.
	st.max, st.all = 0, nil
	GetMany(ctx, st, keys[:4], 1)
	if st.max != 1 {
		t.Errorf("parallel 1: %d reads at the same time", st.max)
	}
}
