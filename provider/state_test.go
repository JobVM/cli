// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
)

func TestMemStateVersions(t *testing.T) {
	ctx := context.Background()
	s := &MemState{}
	if v, ver, err := s.Get(ctx, "k"); v != nil || ver != "" || err != nil {
		t.Fatalf("missing key: %q %q %v", v, ver, err)
	}
	if err := s.Put(ctx, "k", []byte("a"), "x"); !errors.Is(err, ErrStateConflict) {
		t.Errorf("put with a version on a missing key: %v", err)
	}
	if err := s.Put(ctx, "k", []byte("a"), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "k", []byte("b"), ""); !errors.Is(err, ErrStateConflict) {
		t.Errorf("create of an existing key: %v", err)
	}
	_, ver, _ := s.Get(ctx, "k")
	if err := s.Put(ctx, "k", []byte("b"), ver); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "k", []byte("c"), ver); !errors.Is(err, ErrStateConflict) {
		t.Errorf("old version: %v", err)
	}
}

// TestUpdateStateConcurrent: parallel updates of a counter lose no update.
func TestUpdateStateConcurrent(t *testing.T) {
	ctx := context.Background()
	s := &MemState{}
	var wg sync.WaitGroup
	var mu sync.Mutex
	failed := 0
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := UpdateState(ctx, s, "n", func(old []byte) ([]byte, error) {
				n, _ := strconv.Atoi(string(old))
				return []byte(strconv.Itoa(n + 1)), nil
			})
			if err != nil {
				mu.Lock()
				failed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	v, _, _ := s.Get(ctx, "n")
	n, _ := strconv.Atoi(string(v))
	if n+failed != 20 {
		t.Errorf("counter %d, failed %d: an update was lost", n, failed)
	}
}

// conflictStore fails the first Put with a conflict.
type conflictStore struct {
	MemState
	puts int
}

func (c *conflictStore) Put(ctx context.Context, k string, v []byte, ver string) error {
	c.puts++
	if c.puts == 1 {
		return ErrStateConflict
	}
	return c.MemState.Put(ctx, k, v, ver)
}

func TestUpdateStateRetries(t *testing.T) {
	c := &conflictStore{}
	calls := 0
	err := UpdateState(context.Background(), c, "k", func([]byte) ([]byte, error) { calls++; return []byte("v"), nil })
	if err != nil || calls != 2 || c.puts != 2 {
		t.Errorf("err %v calls %d puts %d", err, calls, c.puts)
	}
	// The same value again: no write.
	UpdateState(context.Background(), c, "k", func(old []byte) ([]byte, error) { return old, nil })
	if c.puts != 2 {
		t.Errorf("unchanged value written: puts %d", c.puts)
	}
}
