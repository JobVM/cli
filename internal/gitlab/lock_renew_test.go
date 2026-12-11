// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

// The renewal and the fencing of the runner lock (security review
// 2026-11-28, findings 3 and 6).

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/provider"
)

// The holder is slower than the lock TTL: the renewal keeps the lock.
func TestTwoInstancesRaceSlowHolder(t *testing.T) {
	gitlabtest.RunnerRaceSlowHolder(t, &provider.MemState{})
}

// A holder that works longer than the TTL keeps the lock: the renewal
// writes a new end time.
//
// The lock clock (Now) is a test clock. Before, the test used the wall
// clock with a 10 ms renewal and a 60 ms TTL. Under CPU load the renewal
// goroutine did not run for more than 60 ms, the lock ended, and b took
// it ("a renewed lock: <nil>, want ErrLockBusy"). Now the test moves the
// clock by half a TTL, and then it waits until a renewal after the move
// writes a new end time. The wait has a long wall-clock limit, so a slow
// scheduler makes the test slower, but it does not change the result.
func TestStateLockRenewal(t *testing.T) {
	ctx := context.Background()
	st := &provider.MemState{}
	const ttl = 60 * time.Millisecond
	var clock atomic.Int64 // Unix nanoseconds of the lock clock
	clock.Store(t0.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	a := &gitlab.StateLock{State: st, Prefix: "p/", TTL: ttl, Renew: 10 * time.Millisecond, Now: now}
	b := &gitlab.StateLock{State: st, Prefix: "p/", TTL: ttl, Wait: time.Millisecond, Poll: time.Millisecond, Now: now}
	la, err := a.Lock(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	until := func() int64 {
		raw, _, err := st.Get(ctx, a.LockKey("k"))
		if err != nil || raw == nil {
			return 0
		}
		var v struct {
			Until int64 `json:"u"`
		}
		_ = json.Unmarshal(raw, &v)
		return v.Until
	}
	// 8 steps of TTL/2: the clock moves 4 TTLs. Without a renewal, the
	// lock ends after 2 steps.
	for i := range 8 {
		clock.Add(int64(ttl / 2))
		want := now().Add(ttl).UnixMilli() // an end time written after the move
		limit := time.Now().Add(10 * time.Second)
		for until() < want {
			if time.Now().After(limit) {
				t.Fatalf("step %d: no renewal after the clock moved (end time %d, want %d or later)", i, until(), want)
			}
			time.Sleep(time.Millisecond)
		}
	}
	if _, err := b.Lock(ctx, "k"); !errors.Is(err, gitlab.ErrLockBusy) {
		t.Fatalf("a renewed lock: %v, want ErrLockBusy", err)
	}
	if err := la.Check(ctx); err != nil {
		t.Fatalf("check of a renewed lock: %v", err)
	}
	la.Unlock()
	if err := la.Check(ctx); !errors.Is(err, gitlab.ErrLockLost) {
		t.Errorf("check after unlock: %v, want ErrLockLost", err)
	}
	lb, err := b.Lock(ctx, "k")
	if err != nil {
		t.Fatalf("after unlock: %v", err)
	}
	lb.Unlock()
}

// Another instance took the lock (a write with another generation):
// Check of the old holder fails, and its Unlock does not free the lock
// of the new holder.
func TestStateLockFencing(t *testing.T) {
	ctx := context.Background()
	st := &provider.MemState{}
	a := &gitlab.StateLock{State: st, Prefix: "p/", Renew: time.Hour}
	la, err := a.Lock(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	if err := la.Check(ctx); err != nil {
		t.Fatalf("check: %v", err)
	}
	k := a.LockKey("k")
	_, ver, _ := st.Get(ctx, k)
	other := []byte(`{"o":"other","u":` + "9999999999999" + `}`)
	if err := st.Put(ctx, k, other, ver); err != nil {
		t.Fatal(err)
	}
	if err := la.Check(ctx); !errors.Is(err, gitlab.ErrLockLost) {
		t.Fatalf("check after a takeover: %v, want ErrLockLost", err)
	}
	la.Unlock()
	if b, _, _ := st.Get(ctx, k); string(b) != string(other) {
		t.Errorf("the old holder changed the lock of the new holder: %s", b)
	}
}

// A lock past its end time (no renewal) fails Check: another instance
// can take it at any time.
func TestStateLockCheckAfterEnd(t *testing.T) {
	ctx := context.Background()
	now := t0
	l := &gitlab.StateLock{State: &provider.MemState{}, Prefix: "p/", Renew: time.Hour, Now: func() time.Time { return now }}
	lease, err := l.Lock(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Unlock()
	now = now.Add(gitlab.DefaultLockTTL)
	if err := lease.Check(ctx); !errors.Is(err, gitlab.ErrLockLost) {
		t.Errorf("check after the end time: %v, want ErrLockLost", err)
	}
}

// testLocker is a Locker for the Forge tests. The lease fails Check from
// the check number failAt (1 is the first; 0: never). block holds the
// lock of key until release is closed.
type testLocker struct {
	mu      sync.Mutex
	failAt  int
	checks  int
	block   string
	entered chan struct{}
	release chan struct{}
}

type testLease struct{ l *testLocker }

func (l *testLocker) Lock(ctx context.Context, key string) (gitlab.Lease, error) {
	if l.block != "" && strings.HasPrefix(key, l.block) {
		close(l.entered)
		select {
		case <-l.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return testLease{l}, nil
}

func (t testLease) Check(context.Context) error {
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	t.l.checks++
	if t.l.failAt > 0 && t.l.checks >= t.l.failAt {
		return gitlab.ErrLockLost
	}
	return nil
}

func (testLease) Unlock() {}

// A lost lock stops the holder before each write that matters: the
// runner create, the token store write and the token reset.
func TestForgeFencing(t *testing.T) {
	req := provider.CredentialRequest{Target: provider.ForgeTarget{Owner: "acme"},
		Name: gitlab.RunnerName("jobvm", "jobvm/cpu=2"), Labels: []string{"jobvm/cpu=2"}}
	cases := []struct {
		name    string
		exists  bool // the runner exists with no stored token
		failAt  int
		creates int
		resets  int
	}{
		{"no create", false, 1, 0, 0},
		{"no store write after the create", false, 2, 1, 0},
		{"no reset", true, 1, 0, 0},
		{"no store write after the reset", true, 2, 0, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := gitlabtest.New()
			defer fake.Close()
			fake.Groups["acme"] = 9
			if c.exists {
				fake.Runners[5] = &gitlabtest.Runner{ID: 5, Type: "group_type", OwnerID: 9, Description: req.Name, Token: "glrt-old"}
			}
			sec := gitlabtest.NewSecrets()
			f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()},
				Tokens: &gitlab.SecretTokens{Store: sec, Prefix: "jobvm_gitlab-runner-"},
				Lock:   &testLocker{failAt: c.failAt}}
			_, err := f.RunnerCredential(context.Background(), req)
			if !errors.Is(err, gitlab.ErrLockLost) {
				t.Fatalf("err %v, want ErrLockLost", err)
			}
			if n := fake.Count("POST /user/runners"); n != c.creates {
				t.Errorf("creates %d, want %d", n, c.creates)
			}
			if n := fake.Count("POST /runners/:id/reset_authentication_token"); n != c.resets {
				t.Errorf("resets %d, want %d", n, c.resets)
			}
			if n := len(sec.Names()); n != 0 {
				t.Errorf("%d token secrets after a lost lock, want 0", n)
			}
		})
	}
}

// The process mutex is for each store key: a slow setup of one runner
// does not block the setup of another runner (finding 6).
func TestForgeKeyMutex(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Groups["acme"] = 9
	slow := gitlab.RunnerName("jobvm", "jobvm/cpu=2")
	lk := &testLocker{block: slow, entered: make(chan struct{}), release: make(chan struct{})}
	f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}, Lock: lk}
	target := provider.ForgeTarget{Owner: "acme"}
	done := make(chan error, 1)
	go func() {
		_, err := f.RunnerCredential(context.Background(), provider.CredentialRequest{Target: target, Name: slow, Labels: []string{"jobvm/cpu=2"}})
		done <- err
	}()
	<-lk.entered // the first call holds the mutex of its key and waits
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := f.RunnerCredential(ctx, provider.CredentialRequest{Target: target,
		Name: gitlab.RunnerName("jobvm", "jobvm/cpu=4"), Labels: []string{"jobvm/cpu=4"}})
	if err != nil || c.Secret == "" {
		t.Fatalf("another runner waited for the slow one: %v", err)
	}
	// A second call for the slow runner waits for its key mutex; its
	// context ends it.
	short, cancel2 := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel2()
	if _, err := f.RunnerCredential(short, provider.CredentialRequest{Target: target, Name: slow, Labels: []string{"jobvm/cpu=2"}}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("same key: %v, want the context error", err)
	}
	close(lk.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n := fake.Count("POST /user/runners"); n != 2 {
		t.Errorf("creates %d, want 2", n)
	}
}
