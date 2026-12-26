// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

// The runner lock across controller instances. Two instances that make
// the runner of one tag set at the same time make two runners, or the
// second one resets the token of the first one (the VMs with the first
// token then stop to get jobs). The lock is one state key for each runner
// (store key). The first write is create-only (GCS ifGenerationMatch=0,
// as the job end claim in server/jobendclaim.go). A lock has an end time,
// so the lock of a stopped instance does not stay.
//
// The holder renews the lock while it works: GitLab can be slow, and the
// work can take longer than the TTL (security review 2026-11-28,
// finding 3). Each renewal is a write with the version (GCS generation)
// of the last write of the holder. The version is also the fencing
// token: before each write that matters (a token reset, a runner create,
// a token secret write), the holder calls Lease.Check. Check reads the
// key and compares its version with the version of the last write of
// the holder. Another version tells that another instance took the lock,
// and the holder stops before the write.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/reqwork"
	"github.com/jobvm/cli/provider"
)

// Locker gives a lock for a key across all controller instances.
type Locker interface {
	// Lock waits for the lock of key. The error is ErrLockBusy when
	// another holder keeps it for too long.
	Lock(ctx context.Context, key string) (Lease, error)
}

// Lease is a held lock.
type Lease interface {
	// Check returns nil when this holder still holds the lock. It
	// returns ErrLockLost when another holder took it, or when the lock
	// ended. Call it before each write that another holder must not
	// repeat or undo.
	Check(ctx context.Context) error
	// Unlock frees the lock. It does not free the lock of another holder.
	Unlock()
}

// ErrLockBusy tells that another controller instance holds the lock.
var ErrLockBusy = errors.New("gitlab: the runner lock is held by another controller instance")

// ErrLockLost tells that the holder does not hold the lock any more.
var ErrLockLost = errors.New("gitlab: the runner lock was lost (it ended, or another controller instance took it)")

// The defaults of StateLock.
const (
	DefaultLockTTL  = 3 * time.Minute
	DefaultLockWait = time.Minute
	DefaultLockPoll = 250 * time.Millisecond
)

// StateLock is a Locker in a provider.StateStore.
type StateLock struct {
	State provider.StateStore
	// Prefix is the start of each lock key, for example
	// "items/gitlab-lock/production/". The key adds 32 hex characters.
	Prefix string
	// TTL is the life of a lock after its last renewal. A lock older than
	// TTL is free. 0: DefaultLockTTL.
	TTL time.Duration
	// Renew is the time between two renewals of a held lock. 0: TTL/3.
	Renew time.Duration
	// Wait is the longest wait for a lock. 0: DefaultLockWait.
	Wait time.Duration
	// Poll is the time between two reads of a held lock. 0:
	// DefaultLockPoll.
	Poll time.Duration
	// Now is the clock of the lock end time. Nil: time.Now.
	Now func() time.Time
}

var _ Locker = (*StateLock)(nil)

// lockValue is the value of a lock key. {} is a free lock.
type lockValue struct {
	Owner string `json:"o,omitempty"`
	Until int64  `json:"u,omitempty"` // Unix milliseconds
}

func orDur(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

func (l *StateLock) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

func (l *StateLock) ttl() time.Duration { return orDur(l.TTL, DefaultLockTTL) }

func (l *StateLock) renewEvery() time.Duration {
	if d := orDur(l.Renew, l.ttl()/3); d > 0 {
		return d
	}
	return time.Millisecond
}

// LockKey returns the state key of the lock of key.
func (l *StateLock) LockKey(key string) string {
	h := sha256.Sum256([]byte(key))
	return l.Prefix + hex.EncodeToString(h[:16])
}

func newOwner() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// value returns the lock value of owner with a new end time.
func (l *StateLock) value(owner string) ([]byte, int64) {
	until := l.now().Add(l.ttl()).UnixMilli()
	b, _ := json.Marshal(lockValue{Owner: owner, Until: until})
	return b, until
}

// Lock implements Locker.
func (l *StateLock) Lock(ctx context.Context, key string) (Lease, error) {
	k := l.LockKey(key)
	owner := newOwner()
	// The wait uses the wall clock; Now is the clock of the lock end time.
	end := time.Now().Add(orDur(l.Wait, DefaultLockWait))
	for {
		mine, until := l.value(owner)
		err := l.State.Put(ctx, k, mine, "")
		if err == nil {
			return l.held(ctx, k, owner, mine, until)
		}
		if !errors.Is(err, provider.ErrStateConflict) {
			return nil, fmt.Errorf("gitlab: runner lock: %w", err)
		}
		b, ver, err := l.State.Get(ctx, k)
		if err != nil {
			return nil, fmt.Errorf("gitlab: runner lock: %w", err)
		}
		if b != nil {
			var v lockValue
			_ = json.Unmarshal(b, &v) // a bad value is a free lock
			switch {
			case v.Owner == owner:
				// The answer of the create was lost, but the create was done.
				return l.start(k, owner, b, ver, v.Until), nil
			case v.Owner == "" || v.Until < l.now().UnixMilli():
				// A free lock, or the lock of a holder that stopped.
				mine, until := l.value(owner)
				err := l.State.Put(ctx, k, mine, ver)
				if err == nil {
					return l.held(ctx, k, owner, mine, until)
				}
				if !errors.Is(err, provider.ErrStateConflict) {
					return nil, fmt.Errorf("gitlab: runner lock: %w", err)
				}
				continue // another instance took it first: read again
			}
		}
		if !time.Now().Before(end) {
			return nil, ErrLockBusy
		}
		t := time.NewTimer(orDur(l.Poll, DefaultLockPoll))
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

// held reads the version of the write mine of owner and starts the
// lease. Put does not return the version, so a read gets it. Another
// value in the read tells that the lock ended and another holder took
// it (the write and the read had more than TTL between them).
func (l *StateLock) held(ctx context.Context, k, owner string, mine []byte, until int64) (Lease, error) {
	b, ver, err := l.State.Get(ctx, k)
	if err != nil {
		// The lock ends at its end time; the next Lock takes it.
		return nil, fmt.Errorf("gitlab: runner lock: %w", err)
	}
	if !bytes.Equal(b, mine) {
		return nil, ErrLockLost
	}
	return l.start(k, owner, mine, ver, until), nil
}

// start starts the renewal of a held lock.
func (l *StateLock) start(k, owner string, last []byte, ver string, until int64) *stateLease {
	s := &stateLease{l: l, k: k, owner: owner, last: last, ver: ver, until: until,
		stop: make(chan struct{}), done: make(chan struct{})}
	go s.renewLoop()
	return s
}

// stateLease is a held StateLock.
type stateLease struct {
	l     *StateLock
	k     string
	owner string

	mu    sync.Mutex
	last  []byte // the last value that this holder wrote
	ver   string // its version (the fencing token); "": not known
	until int64  // its end time (Unix milliseconds)
	lost  bool

	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
}

func (s *stateLease) renewLoop() {
	defer close(s.done)
	every := s.l.renewEvery()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			held := true // after a panic: try again at the next renewal
			_ = reqwork.Catch("the renewal of a runner lock", func() error { held = s.renew(every); return nil })
			if !held {
				return
			}
		}
	}
}

// renew writes a new end time with the version of the last write. It
// returns false when the lock is lost: the renewal then stops. A write
// error that is not a conflict is tried again at the next renewal; the
// lock stays valid until its end time.
func (s *stateLease) renew(timeout time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lost {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), max(timeout, time.Second))
	defer cancel()
	if s.ver == "" && !s.sync(ctx) {
		return !s.lost
	}
	if s.l.now().UnixMilli() >= s.until {
		s.lost = true // the lock ended: another holder can have it
		return false
	}
	next, until := s.l.value(s.owner)
	err := s.l.State.Put(ctx, s.k, next, s.ver)
	switch {
	case errors.Is(err, provider.ErrStateConflict):
		s.lost = true
		return false
	case err != nil:
		return true
	}
	s.last, s.until, s.ver = next, until, ""
	s.sync(ctx)
	return true
}

// sync reads the version of the last write (s.ver ""). It returns true
// when it knows the version. Another value marks the lease lost. A read
// error leaves the version not known. s.mu is held.
func (s *stateLease) sync(ctx context.Context) bool {
	b, ver, err := s.l.State.Get(ctx, s.k)
	if err != nil {
		return false
	}
	if !bytes.Equal(b, s.last) {
		s.lost = true
		return false
	}
	s.ver = ver
	return true
}

// Check implements Lease.
func (s *stateLease) Check(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lost {
		return ErrLockLost
	}
	if s.l.now().UnixMilli() >= s.until {
		s.lost = true
		return ErrLockLost
	}
	b, ver, err := s.l.State.Get(ctx, s.k)
	if err != nil {
		return fmt.Errorf("gitlab: runner lock check: %w", err)
	}
	switch {
	case s.ver != "" && ver == s.ver:
		return nil
	case s.ver == "" && bytes.Equal(b, s.last):
		s.ver = ver
		return nil
	}
	s.lost = true
	return ErrLockLost
}

// Unlock implements Lease. It stops the renewal, then writes {} only
// when this holder still holds the lock. An error is not returned: the
// lock ends at its end time in all cases.
func (s *stateLease) Unlock() {
	s.stopOnce.Do(func() { close(s.stop) })
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lost {
		return
	}
	s.lost = true // a second Unlock and a later Check do nothing
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b, ver, err := s.l.State.Get(ctx, s.k)
	if err != nil || b == nil {
		return
	}
	var v lockValue
	if json.Unmarshal(b, &v) != nil || v.Owner != s.owner {
		return
	}
	_ = s.l.State.Put(ctx, s.k, []byte("{}"), ver)
}
