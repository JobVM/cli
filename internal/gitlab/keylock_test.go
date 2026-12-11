// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

import (
	"context"
	"errors"
	"testing"
	"time"
)

// The key mutex keeps no entry for a key with no holder and no waiter,
// and a waiter leaves when its context ends (finding 6 of the security
// review 2026-11-28).
func TestKeyLocks(t *testing.T) {
	var k keyLocks
	ctx := context.Background()
	ua, err := k.lock(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	ub, err := k.lock(ctx, "b") // another key: no wait
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	if _, err := k.lock(short, "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("held key: %v, want the context error", err)
	}
	got := make(chan struct{})
	go func() {
		u, err := k.lock(ctx, "a")
		if err == nil {
			u()
		}
		close(got)
	}()
	time.Sleep(10 * time.Millisecond)
	ua()
	<-got
	ub()
	if n := k.size(); n != 0 {
		t.Errorf("%d keys after all unlocks, want 0", n)
	}
}
