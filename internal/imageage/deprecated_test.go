// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package imageage

import (
	"context"
	"testing"
	"time"
)

// A runner that GitHub refused for its version (H1,
// docs/research/competitors/oss-ideas-2026-11.md) flags a rebuild of each
// family whose newest image is older than the refusal. A newer image
// clears the flag of its family. The next Tick after the note reads the
// images again.
func TestRunnerDeprecatedFlagsRebuild(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	src := &fakeSource{imgs: []Image{
		{Family: "a", Name: "a-1", Created: now.Add(-48 * time.Hour)},
		{Family: "b", Name: "b-1", Created: now.Add(-24 * time.Hour)},
	}}
	tr := &Tracker{Source: src, Now: func() time.Time { return now }}
	_ = tr.Tick(context.Background())
	for _, l := range tr.Lines() {
		if l.RebuildNeeded {
			t.Fatalf("rebuild flag before a refusal: %+v", l)
		}
	}
	if !deprecatedAt(tr).IsZero() {
		t.Fatal("deprecated time before a refusal")
	}
	tr.NoteRunnerDeprecated(now)
	if deprecatedAt(tr) != now {
		t.Errorf("deprecated time %v", deprecatedAt(tr))
	}
	for _, l := range tr.Lines() {
		if !l.RebuildNeeded {
			t.Errorf("no rebuild flag after a refusal: %+v", l)
		}
	}
	// A new image of family b, one hour later. The note makes the next
	// Tick read again, before the interval.
	now = now.Add(time.Hour)
	src.imgs = []Image{
		{Family: "a", Name: "a-1", Created: now.Add(-49 * time.Hour)},
		{Family: "b", Name: "b-2", Created: now.Add(-time.Minute)},
	}
	_ = tr.Tick(context.Background())
	if src.calls != 2 {
		t.Fatalf("reads %d, want 2", src.calls)
	}
	ls := tr.Lines()
	if !ls[0].RebuildNeeded || ls[1].RebuildNeeded {
		t.Errorf("lines %+v", ls)
	}
	// An older note does not move the time back.
	tr.NoteRunnerDeprecated(now.Add(-10 * time.Hour))
	if deprecatedAt(tr) != now.Add(-time.Hour) {
		t.Errorf("deprecated time moved back: %v", deprecatedAt(tr))
	}
	var nilTr *Tracker
	nilTr.NoteRunnerDeprecated(now) // no panic
}

// deprecatedAt returns the time of the last runner version refusal.
func deprecatedAt(t *Tracker) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.deprecated
}
