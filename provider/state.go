// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

// The StateStore port: small shared state of the controller, for example
// the counters of the spot flip rule (the design notes).
// All controller instances of one install see the same values.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

// ErrStateConflict tells that another writer changed the value first.
// The caller reads the value again and retries.
var ErrStateConflict = errors.New("state: changed by another writer")

// ErrStateBusy tells that the store refused a write because the key got
// too many writes in a short time, also after the retries of the store
// (GCS: HTTP 429, about one write per second on one object). The value
// did not change. A caller can wait some time and update again.
var ErrStateBusy = errors.New("state: too many writes to the key")

type busyNowKey struct{}

// WithBusyNow returns a context for a Put that gets ErrStateBusy at the
// first refused write, with no retry in the store. The version of the
// caller is old after such an answer: a new read is better than a retry
// when many writers use one key. A store can ignore it.
func WithBusyNow(ctx context.Context) context.Context {
	return context.WithValue(ctx, busyNowKey{}, true)
}

// BusyNow tells if ctx is from WithBusyNow.
func BusyNow(ctx context.Context) bool { return ctx.Value(busyNowKey{}) != nil }

// StateStore reads and writes small values (a few kB) by key, with an
// optimistic version check. A key is a path of [a-z0-9-/] parts.
type StateStore interface {
	// Get returns the value and its version. A missing key gives a nil
	// value, an empty version and no error.
	Get(ctx context.Context, key string) (value []byte, version string, err error)
	// Put writes the value when the stored version is still version. An
	// empty version means: the key must not exist. Else Put returns
	// ErrStateConflict (wrapped).
	Put(ctx context.Context, key string, value []byte, version string) error
}

// StateLister is an optional part of a StateStore: ListKeys returns the
// keys that start with prefix. A reader of many keys that can be missing
// asks for the list first. The caller can have the right to read the keys
// but not to list them: then ListKeys returns an error.
type StateLister interface {
	ListKeys(ctx context.Context, prefix string) ([]string, error)
}

// ItemKeysPrefix is the key prefix of the item keys (ItemState).
const ItemKeysPrefix = "items/"

// ItemState is an optional part of a StateStore. ItemKeys true tells
// that many small keys under ItemKeysPrefix are cheap, that a write to one
// key does not slow the writes to other keys, and that the store deletes
// these keys some days after their last write (GCS: a lifecycle rule of
// the bucket, Terraform main.tf). A caller can then give one item (for
// example the end of one job) its own key, with no shared key and no
// write limit of one object (scalability study 2026-11, R3).
type ItemState interface {
	ItemKeys() bool
}

// HasItemKeys tells if st has item keys (ItemState).
func HasItemKeys(st StateStore) bool {
	is, ok := st.(ItemState)
	return ok && is.ItemKeys()
}

// StatePruner is an optional part of a StateStore with no item keys (the
// home lab directory). PruneOlder deletes at most max keys that start
// with one of the prefixes and whose last write is before the time
// before. It returns the count of deleted keys. A store with item keys
// does not need it: the store deletes those keys itself (GCS: a
// lifecycle rule of the bucket).
type StatePruner interface {
	PruneOlder(ctx context.Context, prefixes []string, before time.Time, max int) (int, error)
}

// UpdateState reads the value of key, calls fn with it (nil when the key
// is missing) and writes the result with a version check. On a conflict
// it waits a short random time, reads again and retries, at most 5 times.
// The random wait spreads the writers of one key (a burst of webhooks
// for jobs in one shard). When fn returns the same bytes, UpdateState
// writes nothing.
func UpdateState(ctx context.Context, st StateStore, key string, fn func(old []byte) ([]byte, error)) error {
	var err error
	for i := range 5 {
		if i > 0 {
			if werr := conflictWait(ctx, i); werr != nil {
				return fmt.Errorf("state %s: %w (after %w)", key, werr, err)
			}
		}
		var old []byte
		var ver string
		if old, ver, err = st.Get(ctx, key); err != nil {
			return err
		}
		var next []byte
		if next, err = fn(old); err != nil {
			return err
		}
		if old != nil && string(next) == string(old) {
			return nil
		}
		if err = st.Put(ctx, key, next, ver); err == nil || !errors.Is(err, ErrStateConflict) {
			return err
		}
	}
	return fmt.Errorf("state %s: %w", key, err)
}

// GetMany reads keys with at most parallel reads at the same time (1 or
// less: one after the other). Value i and error i are the answer for
// key i. A reader of many shard keys uses it: the janitor reads 64
// pending shards and 32 usage shards (scalability study 2026-11, R6). A
// panic of the store becomes the error of its key.
func GetMany(ctx context.Context, st StateStore, keys []string, parallel int) ([][]byte, []error) {
	vals := make([][]byte, len(keys))
	errs := make([]error, len(keys))
	get := func(i int) {
		defer func() {
			if r := recover(); r != nil {
				errs[i] = fmt.Errorf("state %s: store panic: %v", keys[i], r)
			}
		}()
		vals[i], _, errs[i] = st.Get(ctx, keys[i])
	}
	if parallel <= 1 || len(keys) <= 1 {
		for i := range keys {
			get(i)
		}
		return vals, errs
	}
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i := range keys {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			get(i)
		}()
	}
	wg.Wait()
	return vals, errs
}

// conflictWait waits a random time of 0 to 50 ms times n, or until ctx ends.
func conflictWait(ctx context.Context, n int) error {
	t := time.NewTimer(time.Duration(rand.Int64N(int64(50*time.Millisecond) * int64(n))))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// StateMap decodes a state value that is a JSON object. It keeps the
// entries that it can read. The map is never nil: JSON null makes a map
// nil, and a write to a nil map panics.
func StateMap[V any](b []byte) map[string]V {
	m := map[string]V{}
	if len(b) > 0 {
		_ = json.Unmarshal(b, &m) // a bad value starts again
	}
	if m == nil {
		m = map[string]V{}
	}
	return m
}

// Version returns a version string for a value (a SHA-256 prefix). Stores
// without their own version numbers use it.
func Version(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// MemState is a StateStore in memory. The core uses it when the provider
// has no shared store: then each controller process has its own state.
type MemState struct {
	mu sync.Mutex
	m  map[string][]byte
}

// Get implements StateStore.
func (s *MemState) Get(_ context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.m[key]
	if !ok {
		return nil, "", nil
	}
	return append([]byte(nil), b...), Version(b), nil
}

// Put implements StateStore.
func (s *MemState) Put(_ context.Context, key string, value []byte, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string][]byte{}
	}
	cur, ok := s.m[key]
	if (!ok && version != "") || (ok && version != Version(cur)) {
		return fmt.Errorf("state %s: %w", key, ErrStateConflict)
	}
	s.m[key] = append([]byte(nil), value...)
	return nil
}
