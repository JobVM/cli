// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/provider"
)

func TestStateLockBusyAndFree(t *testing.T) {
	ctx := context.Background()
	st := &provider.MemState{}
	now := t0
	clock := func() time.Time { return now }
	a := &gitlab.StateLock{State: st, Prefix: "gitlab/test/lock/", Wait: time.Millisecond, Poll: time.Millisecond, Now: clock}
	b := &gitlab.StateLock{State: st, Prefix: "gitlab/test/lock/", Wait: time.Millisecond, Poll: time.Millisecond, Now: clock}
	unlock, err := a.Lock(ctx, "k1")
	if err != nil {
		t.Fatal(err)
	}
	// The lock of another key is free.
	if u, err := b.Lock(ctx, "k2"); err != nil {
		t.Fatal(err)
	} else {
		u.Unlock()
	}
	// The held key: busy after the wait (1 ms of wall time).
	if _, err := b.Lock(ctx, "k1"); !errors.Is(err, gitlab.ErrLockBusy) {
		t.Fatalf("held lock: %v, want ErrLockBusy", err)
	}
	unlock.Unlock()
	u, err := b.Lock(ctx, "k1")
	if err != nil {
		t.Fatalf("after unlock: %v", err)
	}
	// A lock older than its TTL is free: a stopped holder.
	now = now.Add(gitlab.DefaultLockTTL + time.Second)
	u2, err := a.Lock(ctx, "k1")
	if err != nil {
		t.Fatalf("expired lock: %v", err)
	}
	// The old holder's unlock does not free the lock of the new holder.
	u.Unlock()
	if _, err := b.Lock(ctx, "k1"); !errors.Is(err, gitlab.ErrLockBusy) {
		t.Fatalf("an old unlock freed the lock: %v", err)
	}
	u2.Unlock()
}

// TestTwoInstancesRaceForOneRunner: two controller instances make the
// runner of one tag set at the same time (gitlabtest.RunnerRace).
func TestTwoInstancesRaceForOneRunner(t *testing.T) {
	gitlabtest.RunnerRace(t, &provider.MemState{})
}

func TestStateLockContext(t *testing.T) {
	st := &provider.MemState{}
	l := &gitlab.StateLock{State: st, Prefix: "p/", Wait: time.Hour, Poll: time.Millisecond}
	if _, err := l.Lock(context.Background(), "k"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := l.Lock(ctx, "k"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err %v, want the context error", err)
	}
}
