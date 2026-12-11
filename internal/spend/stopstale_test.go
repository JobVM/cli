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

// failGetState fails each read while fail is true, and counts the reads.
type failGetState struct {
	provider.MemState
	mu    sync.Mutex
	fail  bool
	reads int
}

func (f *failGetState) Get(ctx context.Context, key string) ([]byte, string, error) {
	f.mu.Lock()
	f.reads++
	fail := f.fail
	f.mu.Unlock()
	if fail {
		return nil, "", errors.New("store down")
	}
	return f.MemState.Get(ctx, key)
}

func (f *failGetState) setFail(v bool) {
	f.mu.Lock()
	f.fail = v
	f.mu.Unlock()
}

// A read error of the budget stop: the first call gets the store error,
// the next calls in the TTL get ErrStale with the last good state and no
// read, and a good read or a write ends the stale state.
func TestGetStopStaleAfterReadError(t *testing.T) {
	st := &failGetState{}
	writer := &Ledger{Store: st, Env: "production", TTL: -1}
	l := &Ledger{Store: st, Env: "production", TTL: 30 * time.Second}
	now := time.Date(2026, 11, 21, 9, 15, 0, 0, time.UTC)
	n, _, err := ParsePush(pushBody(t, docNotice))
	if err != nil {
		t.Fatal(err)
	}
	if out, _, err := writer.ApplyBudget(ctx, n, 1, now); err != nil || out != BudgetStopped {
		t.Fatal(out, err)
	}
	if s, err := l.GetStop(ctx, now); err != nil || !s.Active(now) {
		t.Fatalf("good read: %+v %v", s, err)
	}
	st.setFail(true)
	t1 := now.Add(time.Minute)
	s, err := l.GetStop(ctx, t1)
	if err == nil || errors.Is(err, ErrStale) || !s.Active(t1) {
		t.Fatalf("read error: %+v %v, want the last stop and the store error", s, err)
	}
	st.reads = 0
	for i := range 5 {
		s, err := l.GetStop(ctx, t1.Add(time.Duration(i)*time.Second))
		if !errors.Is(err, ErrStale) || !s.Active(t1) {
			t.Fatalf("call %d in the TTL: %+v %v, want the last stop and ErrStale", i, s, err)
		}
	}
	if st.reads != 0 {
		t.Errorf("%d reads in the TTL after an error, want 0", st.reads)
	}
	// After the TTL: a new read, and its error again.
	if _, err := l.GetStop(ctx, t1.Add(30*time.Second)); err == nil || errors.Is(err, ErrStale) || st.reads != 1 {
		t.Fatalf("after the TTL: %v, reads %d", err, st.reads)
	}
	// A good read ends the stale state.
	st.setFail(false)
	if _, err := l.GetStop(ctx, t1.Add(time.Minute)); err != nil {
		t.Fatalf("good read: %v", err)
	}
	if _, err := l.GetStop(ctx, t1.Add(time.Minute+time.Second)); err != nil {
		t.Fatalf("cache after a good read: %v", err)
	}
	// A write of this ledger also ends it.
	st.setFail(true)
	t2 := t1.Add(5 * time.Minute)
	if _, err := l.GetStop(ctx, t2); err == nil {
		t.Fatal("want a read error")
	}
	st.setFail(false)
	if _, err := l.Resume(ctx, "ops", t2); err != nil {
		t.Fatal(err)
	}
	if s, err := l.GetStop(ctx, t2.Add(time.Second)); err != nil || s.Active(t2) {
		t.Fatalf("after a write: %+v %v", s, err)
	}
}

// A new ledger with no good read: no stop (fail open) and an error, also
// from the cache in the TTL.
func TestGetStopFirstReadErrorStale(t *testing.T) {
	st := &failGetState{fail: true}
	l := &Ledger{Store: st, Env: "production", TTL: 30 * time.Second}
	now := time.Date(2026, 11, 21, 9, 15, 0, 0, time.UTC)
	if s, err := l.GetStop(ctx, now); err == nil || errors.Is(err, ErrStale) || s.Active(now) {
		t.Fatalf("first read: %+v %v", s, err)
	}
	if s, err := l.GetStop(ctx, now.Add(time.Second)); !errors.Is(err, ErrStale) || s.Active(now) {
		t.Fatalf("in the TTL: %+v %v", s, err)
	}
}

// Concurrent calls during a read error (run with -race).
func TestGetStopStaleConcurrent(t *testing.T) {
	st := &failGetState{fail: true}
	l := &Ledger{Store: st, Env: "production", TTL: 30 * time.Second}
	now := time.Date(2026, 11, 21, 9, 15, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := l.GetStop(ctx, now); err == nil {
				t.Error("want an error")
			}
		})
	}
	wg.Wait()
}
