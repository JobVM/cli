// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package filestate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func TestFileState(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s := &FileState{Dir: dir}
	if v, ver, err := s.Get(ctx, "spot-flip"); v != nil || ver != "" || err != nil {
		t.Fatalf("missing: %q %q %v", v, ver, err)
	}
	if err := s.Put(ctx, "spot-flip", []byte("1"), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "spot-flip", []byte("2"), ""); !errors.Is(err, provider.ErrStateConflict) {
		t.Errorf("create twice: %v", err)
	}
	_, ver, _ := s.Get(ctx, "spot-flip")
	if err := s.Put(ctx, "spot-flip", []byte("2"), ver); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "spot-flip", []byte("3"), ver); !errors.Is(err, provider.ErrStateConflict) {
		t.Errorf("old version: %v", err)
	}
	// A second process (a restart) reads the same file.
	v, _, _ := (&FileState{Dir: dir}).Get(ctx, "spot-flip")
	if string(v) != "2" {
		t.Errorf("value %q", v)
	}
	if _, err := os.Stat(filepath.Join(dir, "keys", "spot-flip.json")); err != nil {
		t.Error(err)
	}
	if _, _, err := s.Get(ctx, "../x"); err == nil {
		t.Error("bad key accepted")
	}
}

// The keys "a/b" and "a_b" have different files.
func TestFileStateNoCollision(t *testing.T) {
	ctx := context.Background()
	s := &FileState{Dir: t.TempDir()}
	if err := s.Put(ctx, "a/b", []byte("slash"), ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "a_b", []byte("underscore"), ""); err != nil {
		t.Fatalf("a_b: %v", err)
	}
	for key, want := range map[string]string{"a/b": "slash", "a_b": "underscore"} {
		if v, _, err := s.Get(ctx, key); err != nil || string(v) != want {
			t.Errorf("%s: %q %v, want %q", key, v, err, want)
		}
	}
}

// A file with the old name (before the escaped names) is read, and the
// next Put moves it to the new name.
func TestFileStateOldName(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	key := "usage/prod/2026-11/01"
	old := filepath.Join(dir, "usage_prod_2026-11_01.json")
	if err := os.WriteFile(old, []byte("7"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &FileState{Dir: dir}
	v, ver, err := s.Get(ctx, key)
	if err != nil || string(v) != "7" || ver != provider.Version([]byte("7")) {
		t.Fatalf("old file: %q %q %v", v, ver, err)
	}
	if err := s.Put(ctx, key, []byte("8"), ""); !errors.Is(err, provider.ErrStateConflict) {
		t.Errorf("create over the old file: %v", err)
	}
	if err := s.Put(ctx, key, []byte("8"), ver); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old file after the Put: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keys", "usage%2Fprod%2F2026-11%2F01.json")); err != nil {
		t.Error(err)
	}
	if v, _, err := s.Get(ctx, key); err != nil || string(v) != "8" {
		t.Errorf("after the Put: %q %v", v, err)
	}
}

// putAged writes key and sets the modification time of its file.
func putAged(t *testing.T, s *FileState, key string, at time.Time) {
	t.Helper()
	if err := s.Put(context.Background(), key, []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	p, _, _ := s.paths(key)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
}

// TestPruneOlder: the prune removes the old keys with a prefix only. A
// fresh key and an old key with no prefix of the prune stay.
func TestPruneOlder(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "state")
	s := &FileState{Dir: dir}
	now := time.Now()
	old := now.Add(-50 * 24 * time.Hour)
	putAged(t, s, "rerun/prod/acme-web/1/1", old)
	putAged(t, s, "rerun/prod/acme-web/2/1", now.Add(-44*24*time.Hour))
	putAged(t, s, "preempt-claim/prod/7-1", old)
	putAged(t, s, "items/gitlab-retry/prod/3-4", old)
	putAged(t, s, "items/gitlab-job/prod/3-4", old) // no prefix of the prune
	putAged(t, s, "spot-flip", old)                 // no prefix of the prune
	// A file of the old layout.
	oldFile := filepath.Join(dir, "preempt-claim_prod_8-1.json")
	if err := os.WriteFile(oldFile, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oldFile, old, old); err != nil {
		t.Fatal(err)
	}
	prefixes := []string{"rerun/", "preempt-claim/", "items/gitlab-retry/"}
	before := now.Add(-45 * 24 * time.Hour)
	n, err := s.PruneOlder(ctx, prefixes, before, 100)
	if err != nil || n != 4 {
		t.Fatalf("removed %d, %v; want 4", n, err)
	}
	for key, kept := range map[string]bool{
		"rerun/prod/acme-web/1/1":     false,
		"rerun/prod/acme-web/2/1":     true,
		"preempt-claim/prod/7-1":      false,
		"preempt-claim/prod/8-1":      false,
		"items/gitlab-retry/prod/3-4": false,
		"items/gitlab-job/prod/3-4":   true,
		"spot-flip":                   true,
	} {
		v, _, err := s.Get(ctx, key)
		if err != nil || (v != nil) != kept {
			t.Errorf("%s: value %q, %v; want kept %v", key, v, err, kept)
		}
	}
	// A second prune finds nothing.
	if n, err := s.PruneOlder(ctx, prefixes, before, 100); err != nil || n != 0 {
		t.Errorf("second prune: %d, %v", n, err)
	}
	// A Put makes an old key fresh again.
	putAged(t, s, "rerun/prod/acme-web/3/1", old)
	_, ver, _ := s.Get(ctx, "rerun/prod/acme-web/3/1")
	if err := s.Put(ctx, "rerun/prod/acme-web/3/1", []byte(`{"n":1}`), ver); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneOlder(ctx, prefixes, before, 100); err != nil || n != 0 {
		t.Errorf("after a new write: %d, %v", n, err)
	}
}

// TestPruneOlderMax: one prune removes at most max keys.
func TestPruneOlderMax(t *testing.T) {
	ctx := context.Background()
	s := &FileState{Dir: filepath.Join(t.TempDir(), "state")}
	old := time.Now().Add(-50 * 24 * time.Hour)
	for i := range 600 { // more than two ReadDir batches
		putAged(t, s, fmt.Sprintf("rerun/prod/r/%d/1", i), old)
	}
	before := time.Now().Add(-time.Hour)
	for _, want := range []int{250, 250, 100, 0} {
		if n, err := s.PruneOlder(ctx, []string{"rerun/"}, before, 250); err != nil || n != want {
			t.Fatalf("removed %d, %v; want %d", n, err, want)
		}
	}
	if n, _ := s.PruneOlder(ctx, nil, before, 10); n != 0 {
		t.Errorf("no prefix: %d", n)
	}
}

// TestPruneOlderNoDir: a store with no directory yet is no error.
func TestPruneOlderNoDir(t *testing.T) {
	s := &FileState{Dir: filepath.Join(t.TempDir(), "none")}
	if n, err := s.PruneOlder(context.Background(), []string{"rerun/"}, time.Now(), 10); n != 0 || err != nil {
		t.Errorf("%d, %v", n, err)
	}
}
