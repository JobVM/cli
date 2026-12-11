// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeClock is a clock that the tests move. It is safe for -race.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// slowStore is a fake secret store. A read waits for release (when it
// is not nil) and then gives value or fail.
type slowStore struct {
	mu      sync.Mutex
	value   string
	fail    error
	release chan struct{}
	started chan struct{} // gets one value at the start of each read
	calls   atomic.Int64
}

func (s *slowStore) Read(ctx context.Context) (string, error) {
	s.calls.Add(1)
	s.mu.Lock()
	rel, started := s.release, s.started
	s.mu.Unlock()
	if started != nil {
		started <- struct{}{}
	}
	if rel != nil {
		select {
		case <-rel:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.value, s.fail
}

func (s *slowStore) set(value string, fail error) {
	s.mu.Lock()
	s.value, s.fail = value, fail
	s.mu.Unlock()
}

// A slow read does not block the other callers: they get the current
// ring at once, and only one read runs.
func TestSealKeysSlowReadDoesNotBlock(t *testing.T) {
	a := SealRing{randKey(t)}
	b, _ := a.Rotate(nil)
	clk := &fakeClock{t: time.Unix(1000, 0)}
	st := &slowStore{value: b.String(), release: make(chan struct{}), started: make(chan struct{}, 1)}
	k := NewSealKeys(a, st.Read)
	k.Now = clk.Now
	k.next = clk.Now().Add(k.ttl())
	clk.Add(11 * time.Minute)
	ctx := context.Background()

	first := make(chan SealRing, 1)
	go func() {
		r, err := k.Ring(ctx)
		if err != nil {
			t.Error(err)
		}
		first <- r
	}()
	<-st.started

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := k.Ring(ctx)
			if err != nil || len(r) != 1 || !bytes.Equal(r[0], a[0]) {
				t.Errorf("during the read: want the old ring, got %d keys, err %v", len(r), err)
			}
			if _, err := k.Seal(ctx, "jit"); err != nil {
				t.Errorf("seal during the read: %v", err)
			}
		}()
	}
	waited := make(chan struct{})
	go func() { wg.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("the other callers wait for the slow read")
	}
	if n := st.calls.Load(); n != 1 {
		t.Fatalf("%d reads at the same time, want 1", n)
	}
	close(st.release)
	if r := <-first; len(r) != 2 {
		t.Fatalf("the caller of the read got %d keys, want 2", len(r))
	}
	if r, _ := k.Ring(ctx); len(r) != 2 || st.calls.Load() != 1 {
		t.Fatalf("after the read: %d keys, %d reads", len(r), st.calls.Load())
	}
}

// A Set during a read wins: the read started before the Set and can
// have the older value.
func TestSealKeysSetDuringRead(t *testing.T) {
	a := SealRing{randKey(t)}
	b, _ := a.Rotate(nil)
	c, _ := b.Rotate(nil)
	clk := &fakeClock{t: time.Unix(1000, 0)}
	st := &slowStore{value: b.String(), release: make(chan struct{}), started: make(chan struct{}, 1)}
	k := NewSealKeys(a, st.Read)
	k.Now = clk.Now
	k.next = clk.Now()
	ctx := context.Background()
	done := make(chan struct{})
	go func() { _, _ = k.Ring(ctx); close(done) }()
	<-st.started
	k.Set(c)
	close(st.release)
	<-done
	r, _ := k.Ring(ctx)
	if len(r) != len(c) || !bytes.Equal(r[0], c[0]) {
		t.Fatal("the read replaced the ring of Set")
	}
}

// A caller with no ring waits for the read that runs, or for its ctx.
func TestSealKeysNoRingWaits(t *testing.T) {
	a := SealRing{randKey(t)}
	clk := &fakeClock{t: time.Unix(1000, 0)}
	st := &slowStore{value: a.String(), release: make(chan struct{}), started: make(chan struct{}, 1)}
	k := NewSealKeys(nil, st.Read)
	k.Now = clk.Now
	k.next = clk.Now()
	ctx := context.Background()
	first := make(chan error, 1)
	go func() { _, err := k.Ring(ctx); first <- err }()
	<-st.started

	cctx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err := k.Ring(cctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("no ring and an ended ctx: %v", err)
	}
	second := make(chan SealRing, 1)
	go func() { r, _ := k.Ring(ctx); second <- r }()
	close(st.release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if r := <-second; len(r) != 1 || !bytes.Equal(r[0], a[0]) {
		t.Fatal("the waiting caller got no ring")
	}
	if n := st.calls.Load(); n != 1 {
		t.Fatalf("%d reads, want 1", n)
	}
}

// A panic in Fetch does not leave a read that never ends.
func TestSealKeysFetchPanic(t *testing.T) {
	a := SealRing{randKey(t)}
	clk := &fakeClock{t: time.Unix(1000, 0)}
	n := 0
	k := NewSealKeys(a, func(context.Context) (string, error) {
		n++
		if n == 1 {
			panic("boom")
		}
		return a.String(), nil
	})
	k.Now = clk.Now
	k.next = clk.Now()
	func() {
		defer func() { _ = recover() }()
		_, _ = k.Ring(context.Background())
	}()
	clk.Add(2 * time.Minute)
	if _, err := k.Ring(context.Background()); err != nil || n != 2 {
		t.Fatalf("after a panic: err %v, %d reads", err, n)
	}
}

// When the reads fail and the ring is older than one rotation period,
// Ring logs a warning at most once in each TTL. The warning has no key.
func TestSealKeysOldRingWarning(t *testing.T) {
	a := SealRing{randKey(t)}
	clk := &fakeClock{t: time.Unix(1000, 0)}
	st := &slowStore{value: a.String()}
	var buf bytes.Buffer
	var bufMu sync.Mutex
	k := NewSealKeys(a, st.Read)
	k.Now = clk.Now
	k.got = clk.Now()
	k.next = clk.Now().Add(k.ttl())
	k.Period = time.Hour
	k.Log = slog.New(slog.NewTextHandler(lockedWriter{&bufMu, &buf}, nil))
	ctx := context.Background()
	warnings := func() int {
		bufMu.Lock()
		defer bufMu.Unlock()
		return strings.Count(buf.String(), "level=WARN")
	}
	st.set("", errors.New("unavailable"))

	// Fail for less than one period: no warning.
	for i := 0; i < 50; i++ {
		clk.Add(time.Minute)
		if r, err := k.Ring(ctx); err != nil || len(r) != 1 {
			t.Fatalf("a failed read: %v", err)
		}
	}
	if w := warnings(); w != 0 {
		t.Fatalf("%d warnings before one period", w)
	}
	// Older than one period: one warning, and no more in the next TTL.
	clk.Add(11 * time.Minute)
	_, _ = k.Ring(ctx)
	if w := warnings(); w != 1 {
		t.Fatalf("%d warnings after one period, want 1", w)
	}
	for i := 0; i < 9; i++ {
		clk.Add(time.Minute)
		_, _ = k.Ring(ctx)
	}
	if w := warnings(); w != 1 {
		t.Fatalf("%d warnings in one TTL, want 1", w)
	}
	clk.Add(time.Minute)
	_, _ = k.Ring(ctx)
	if w := warnings(); w != 2 {
		t.Fatalf("%d warnings after one TTL, want 2", w)
	}
	bufMu.Lock()
	out := buf.String()
	bufMu.Unlock()
	for _, want := range []string{"rotation period", "age=", "period=1h0m0s", "unavailable"} {
		if !strings.Contains(out, want) {
			t.Errorf("the warning has no %q: %s", want, out)
		}
	}
	if strings.Contains(out, hex.EncodeToString(a[0])) || strings.Contains(out, hex.EncodeToString(a[0])[:16]) {
		t.Fatal("the warning shows the key")
	}
	// A good read resets the age.
	st.set(a.String(), nil)
	clk.Add(2 * time.Minute)
	_, _ = k.Ring(ctx)
	st.set("", errors.New("unavailable"))
	for i := 0; i < 30; i++ {
		clk.Add(time.Minute)
		_, _ = k.Ring(ctx)
	}
	if w := warnings(); w != 2 {
		t.Fatalf("%d warnings after a good read, want 2", w)
	}
	// No Period: no warning.
	k2 := NewSealKeys(a, st.Read)
	k2.Now = clk.Now
	k2.got = clk.Now()
	k2.next = clk.Now()
	k2.Log = k.Log
	for i := 0; i < 200; i++ {
		clk.Add(time.Minute)
		_, _ = k2.Ring(ctx)
	}
	if w := warnings(); w != 2 {
		t.Fatalf("%d warnings with no Period, want 2", w)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *bytes.Buffer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}
