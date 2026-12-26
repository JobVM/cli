// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/provider"
)

// panicOnce panics in the write number bad.
type panicOnce struct {
	provider.MemState
	n   atomic.Int32
	bad int32
}

func (s *panicOnce) Put(ctx context.Context, k string, v []byte, ver string) error {
	if s.n.Add(1) == s.bad {
		panic("store: bug")
	}
	return s.MemState.Put(ctx, k, v, ver)
}

// A panic in one renewal is as a write error: the next renewal keeps the
// lock, and Unlock does not wait forever.
func TestStateLockRenewalPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := &panicOnce{bad: 2}
		l, err := (&gitlab.StateLock{State: st, Prefix: "p/", TTL: time.Minute, Renew: 10 * time.Second}).Lock(t.Context(), "k")
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Minute)
		if err := l.Check(t.Context()); err != nil {
			t.Errorf("check after 5 min: %v; want the lock", err)
		}
		l.Unlock()
	})
}
