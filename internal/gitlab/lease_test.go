// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// downState is a state store that fails while getErr or putErr is set.
type downState struct {
	provider.MemState
	getErr, putErr error
}

func (s *downState) Get(ctx context.Context, k string) ([]byte, string, error) {
	if s.getErr != nil {
		return nil, "", s.getErr
	}
	return s.MemState.Get(ctx, k)
}

func (s *downState) Put(ctx context.Context, k string, v []byte, ver string) error {
	if s.putErr != nil {
		return s.putErr
	}
	return s.MemState.Put(ctx, k, v, ver)
}

// newLease takes the lock "k". The renewal loop does not run in the test:
// the test calls renew.
func newLease(t *testing.T) (*stateLease, *downState, *time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	st := &downState{}
	l := &StateLock{State: st, TTL: time.Minute, Renew: time.Hour, Now: func() time.Time { return now }}
	lease, err := l.Lock(context.Background(), "k")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lease.Unlock)
	return lease.(*stateLease), st, &now
}

func otherOwner(t *testing.T, s *stateLease, st *downState) {
	t.Helper()
	_, ver, _ := st.MemState.Get(context.Background(), s.k)
	if err := st.MemState.Put(context.Background(), s.k, []byte(`{"o":"other","u":9999999999999}`), ver); err != nil {
		t.Fatal(err)
	}
}

// A holder that lost the lock must see it at the renewal. If it goes on,
// two controllers change the same runner token, and the VMs of one of them
// get a token that takes no job.
func TestRenewLosesTheLock(t *testing.T) {
	ctx := context.Background()
	t.Run("another holder wrote", func(t *testing.T) {
		s, st, _ := newLease(t)
		otherOwner(t, s, st)
		if s.renew(time.Second) || !errors.Is(s.Check(ctx), ErrLockLost) {
			t.Error("the renewal kept a lock of another holder")
		}
		if s.renew(time.Second) {
			t.Error("a second renewal took the lost lock back")
		}
		if b, _, _ := st.MemState.Get(ctx, s.k); string(b) != `{"o":"other","u":9999999999999}` {
			t.Errorf("the lock of the new holder changed: %s", b)
		}
	})
	t.Run("the end time passed", func(t *testing.T) {
		s, st, now := newLease(t)
		before, _, _ := st.MemState.Get(ctx, s.k)
		*now = now.Add(time.Minute)
		if s.renew(time.Second) || !errors.Is(s.Check(ctx), ErrLockLost) {
			t.Error("the renewal kept a lock after its end time")
		}
		if after, _, _ := st.MemState.Get(ctx, s.k); string(after) != string(before) {
			t.Errorf("a renewal after the end time wrote %s", after)
		}
	})
	t.Run("another holder wrote while the version was not known", func(t *testing.T) {
		s, st, _ := newLease(t)
		st.getErr = errors.New("store down")
		if !s.renew(time.Second) || s.ver != "" {
			t.Fatalf("the write was good and its read failed: the lock must stay, version %q", s.ver)
		}
		st.getErr = nil
		otherOwner(t, s, st)
		if s.renew(time.Second) || !errors.Is(s.Check(ctx), ErrLockLost) {
			t.Error("the renewal kept a lock of another holder")
		}
	})
}

// A short outage of the state store must not end the lock: the lock is
// valid until its end time, and the next renewal writes it.
func TestRenewSurvivesAnOutage(t *testing.T) {
	ctx := context.Background()
	s, st, now := newLease(t)
	first := s.until
	st.putErr, st.getErr = errors.New("store down"), errors.New("store down")
	*now = now.Add(20 * time.Second)
	if !s.renew(time.Second) || s.until != first {
		t.Fatalf("outage: until %d, want the old end time %d and a next renewal", s.until, first)
	}
	if err := s.Check(ctx); err == nil || errors.Is(err, ErrLockLost) {
		t.Errorf("check in the outage: %v; want an error that is not ErrLockLost", err)
	}
	st.putErr, st.getErr = nil, nil
	if !s.renew(time.Second) || s.until != now.Add(time.Minute).UnixMilli() {
		t.Errorf("after the outage: until %d", s.until)
	}
	if err := s.Check(ctx); err != nil {
		t.Errorf("check after the outage: %v", err)
	}
}
