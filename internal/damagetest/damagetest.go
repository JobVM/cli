// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package damagetest checks that code survives a damaged state object.
// Only tests import it.
//
// A state object is a JSON document that the controller writes and reads
// again. A second writer, for example an operator or an older version,
// can leave a document that is valid JSON but has another shape. In Go,
// JSON null makes a map nil, and a write to a nil map panics.
package damagetest

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/jobvm/cli/provider"
)

// bad are the values that replace a part of a document.
var bad = []string{`null`, `{}`, `[]`, `""`, `"x"`, `-1`, `9223372036854775807`, `1e300`, `true`, `[null]`, `{"":null}`}

// Variants returns copies of the JSON document doc. Each copy has one
// value (the document itself, a member or an item, at any depth) replaced
// by one value of bad.
func Variants(doc []byte) [][]byte {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var root any
	if dec.Decode(&root) != nil {
		return nil
	}
	var out [][]byte
	var walk func(v any, set func(any))
	walk = func(v any, set func(any)) {
		for _, s := range bad {
			set(json.RawMessage(s))
			if b, err := json.Marshal(root); err == nil {
				out = append(out, b)
			}
		}
		set(v)
		switch x := v.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(x)) {
				walk(x[k], func(n any) { x[k] = n })
			}
		case []any:
			for i := range x {
				walk(x[i], func(n any) { x[i] = n })
			}
		}
	}
	walk(root, func(n any) { root = n })
	return out
}

// State is a state store in memory. It can list its values.
type State struct {
	mu sync.Mutex
	m  map[string][]byte
}

// New returns a store with a copy of m.
func New(m map[string][]byte) *State {
	if m = maps.Clone(m); m == nil {
		m = map[string][]byte{}
	}
	return &State{m: m}
}

// Values returns a copy of the values.
func (s *State) Values() map[string][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.m)
}

// Get implements provider.StateStore.
func (s *State) Get(_ context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, ok := s.m[key]
	if !ok {
		return nil, "", nil
	}
	return bytes.Clone(b), provider.Version(b), nil
}

// Put implements provider.StateStore.
func (s *State) Put(_ context.Context, key string, value []byte, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.m[key]
	if (!ok && version != "") || (ok && version != provider.Version(cur)) {
		return provider.ErrStateConflict
	}
	s.m[key] = bytes.Clone(value)
	return nil
}

// Check runs op on an empty store to get its state objects. Then it runs
// op again, once for each damaged variant of each object. op must not
// panic. A document that is null must not stay null after op: a writer
// that never replaces it does not work until a person repairs it.
func Check(t testing.TB, op func(st provider.StateStore)) {
	t.Helper()
	check(t, op, true)
}

// CheckNoPanic is Check for an op that does not write each object again.
func CheckNoPanic(t testing.TB, op func(st provider.StateStore)) {
	t.Helper()
	check(t, op, false)
}

func check(t testing.TB, op func(st provider.StateStore), repairs bool) {
	t.Helper()
	first := New(nil)
	op(first)
	good := first.Values()
	if len(good) == 0 {
		t.Fatal("damagetest: op wrote no state object")
	}
	for key, doc := range good {
		for _, v := range Variants(doc) {
			st := New(good)
			st.m[key] = v
			func() {
				defer func() {
					if p := recover(); p != nil {
						t.Errorf("%s with the value %.200s: panic: %v", key, v, p)
					}
				}()
				op(st)
			}()
			if now := st.Values()[key]; repairs && string(v) == "null" && string(now) == "null" {
				t.Errorf("%s stays null", key)
			}
		}
	}
}
