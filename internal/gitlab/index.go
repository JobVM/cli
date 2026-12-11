// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab

// The token index: the list of the token store keys that the controller
// wrote, with the time of the write. The controller service account has
// no list permission on the secrets (Terraform gitlab.tf), so the runner
// janitor (prune.go) reads this index to find the token secrets of the
// runners that are gone. The token rotation reads the time of the last
// write of each key. The index has no token: only the store keys (the
// runner name and its place) and times.

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/provider"
)

// TokenIndex keeps the store keys of the token store.
type TokenIndex interface {
	// Put records that the token of key was written at the time at.
	Put(ctx context.Context, key string, at time.Time) error
	// Remove removes key.
	Remove(ctx context.Context, key string) error
	// All returns each key with the time of its last token write.
	All(ctx context.Context) (map[string]time.Time, error)
}

// MaxIndexKeys limits the keys of the index. The setup has at most
// MaxSetupItems items, and the gitlab.com limit is 50 runners for each
// group or project (Free).
const MaxIndexKeys = 2000

// ParseStoreKey splits a store key (StoreKey) into the runner name and
// its place. ok is false for a key that is not of that form.
func ParseStoreKey(key string) (name string, t Target, ok bool) {
	parts := strings.SplitN(key, "|", 3)
	if len(parts) != 3 || parts[0] == "" || parts[2] == "" {
		return "", Target{}, false
	}
	switch RunnerType(parts[1]) {
	case ProjectRunner, GroupRunner:
	default:
		return "", Target{}, false
	}
	return parts[0], Target{Type: RunnerType(parts[1]), Path: parts[2]}, true
}

// MemIndex is a TokenIndex in memory (tests, one process).
type MemIndex struct {
	mu sync.Mutex
	m  map[string]time.Time
}

// Put implements TokenIndex.
func (x *MemIndex) Put(_ context.Context, key string, at time.Time) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.m == nil {
		x.m = map[string]time.Time{}
	}
	x.m[key] = at
	return nil
}

// Remove implements TokenIndex.
func (x *MemIndex) Remove(_ context.Context, key string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	delete(x.m, key)
	return nil
}

// All implements TokenIndex.
func (x *MemIndex) All(context.Context) (map[string]time.Time, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return maps.Clone(x.m), nil
}

// StateIndex is a TokenIndex in one key of a provider.StateStore. Each
// change is a read and a write with the version (provider.UpdateState),
// so two controller instances do not lose a change.
type StateIndex struct {
	State provider.StateStore
	// Key is the state key, for example "gitlab/production/tokens".
	Key string
}

type indexValue struct {
	Keys map[string]time.Time `json:"keys"`
}

func (x *StateIndex) update(ctx context.Context, fn func(m map[string]time.Time)) error {
	return provider.UpdateState(ctx, x.State, x.Key, func(b []byte) ([]byte, error) {
		var v indexValue
		if len(b) > 0 {
			_ = json.Unmarshal(b, &v) // a bad value: start again
		}
		if v.Keys == nil {
			v.Keys = map[string]time.Time{}
		}
		fn(v.Keys)
		if len(v.Keys) > MaxIndexKeys {
			// Keep the newest writes.
			keys := slices.SortedFunc(maps.Keys(v.Keys), func(a, b string) int { return v.Keys[b].Compare(v.Keys[a]) })
			for _, k := range keys[MaxIndexKeys:] {
				delete(v.Keys, k)
			}
		}
		return json.Marshal(v)
	})
}

// Put implements TokenIndex.
func (x *StateIndex) Put(ctx context.Context, key string, at time.Time) error {
	return x.update(ctx, func(m map[string]time.Time) { m[key] = at.UTC() })
}

// Remove implements TokenIndex.
func (x *StateIndex) Remove(ctx context.Context, key string) error {
	return x.update(ctx, func(m map[string]time.Time) { delete(m, key) })
}

// All implements TokenIndex.
func (x *StateIndex) All(ctx context.Context) (map[string]time.Time, error) {
	b, _, err := x.State.Get(ctx, x.Key)
	if err != nil || len(b) == 0 {
		return map[string]time.Time{}, err
	}
	var v indexValue
	if json.Unmarshal(b, &v) != nil || v.Keys == nil {
		return map[string]time.Time{}, nil
	}
	return v.Keys, nil
}
