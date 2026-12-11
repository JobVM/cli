// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package statelane

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

type firstCallerKey struct{}

// cancelStore ends the context of the first caller (a context with
// firstCallerKey) at its second read and later reads, as the end of the
// request of the first caller does. With hold, that read first waits for
// hold to close. Other contexts read the store as it is.
type cancelStore struct {
	*provider.MemState
	mu      sync.Mutex
	gets    int
	cancel  context.CancelFunc
	hold    chan struct{}
	holding chan struct{}
}

func (c *cancelStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if ctx.Value(firstCallerKey{}) == nil {
		return c.MemState.Get(ctx, key)
	}
	c.mu.Lock()
	c.gets++
	n := c.gets
	c.mu.Unlock()
	if n > 1 {
		if c.hold != nil && n == 2 {
			close(c.holding)
			<-c.hold
		}
		c.cancel()
		return nil, "", ctx.Err()
	}
	return c.MemState.Get(ctx, key)
}

// fullStore has an owner on each lane but lane 17.
func fullStore(t *testing.T) *provider.MemState {
	t.Helper()
	mem := &provider.MemState{}
	for i := 1; i <= Lanes; i++ {
		if i == 17 {
			continue
		}
		if _, err := (&Lane{Store: mem, Prefix: "p", Want: i}).Join(ctx, "x"); err != nil {
			t.Fatal(err)
		}
	}
	return mem
}

// The context of the first caller ends in the scan. Join returns the
// error and keeps no lane; the next Join scans again and takes the free
// lane. Before, Join returned the shared first lane with no error, and
// the instance kept it for the whole period. Review 2026-11-28 evening,
// finding 9.
func TestJoinScanCancelled(t *testing.T) {
	cctx, cancel := context.WithCancel(context.WithValue(ctx, firstCallerKey{}, true))
	defer cancel()
	st := &cancelStore{MemState: fullStore(t), cancel: cancel}
	l := &Lane{Store: st, Prefix: "p", Want: 3, tries: 1}
	k, err := l.Join(cctx, "x")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("join in a cancelled scan: %q %v, want context.Canceled", k, err)
	}
	if k, err := l.Join(ctx, "x"); err != nil || k != LaneKey("p", "x", 17) {
		t.Errorf("next join: %s %v, want the free lane 17", k, err)
	}
}

// A second caller waits for the claim of the first caller, and the
// context of the first caller ends in the scan. The second caller does
// not get the error of the other context: it claims the lane itself.
func TestJoinWaiterAfterCancelledScan(t *testing.T) {
	cctx, cancel := context.WithCancel(context.WithValue(ctx, firstCallerKey{}, true))
	defer cancel()
	st := &cancelStore{MemState: fullStore(t), cancel: cancel, hold: make(chan struct{}), holding: make(chan struct{})}
	l := &Lane{Store: st, Prefix: "p", Want: 3, tries: 1}
	first := make(chan error, 1)
	go func() {
		_, err := l.Join(cctx, "x")
		first <- err
	}()
	<-st.holding
	second := make(chan struct {
		k   string
		err error
	}, 1)
	go func() {
		k, err := l.Join(ctx, "x")
		second <- struct {
			k   string
			err error
		}{k, err}
	}()
	time.Sleep(50 * time.Millisecond) // the second caller waits for the claim
	close(st.hold)
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Errorf("first caller: %v, want context.Canceled", err)
	}
	r := <-second
	if r.err != nil || r.k != LaneKey("p", "x", 17) {
		t.Errorf("second caller: %s %v, want the free lane 17", r.k, r.err)
	}
}
