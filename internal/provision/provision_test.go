// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provision

import (
	"context"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func TestBrakeState(t *testing.T) {
	ctx := context.Background()
	st := &provider.MemState{}
	b, err := ReadBrake(ctx, st, "production")
	if err != nil || b.On {
		t.Fatalf("empty state: %+v %v", b, err)
	}
	// No change: no write.
	if err := UpdateBrake(ctx, st, "production", func(*Brake) bool { return false }); err != nil {
		t.Fatal(err)
	}
	if raw, _, _ := st.Get(ctx, BrakeKey("production")); raw != nil {
		t.Fatalf("wrote %s", raw)
	}
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	if err := UpdateBrake(ctx, st, "production", func(b *Brake) bool { b.On, b.Since, b.Launches = true, now, 30; return true }); err != nil {
		t.Fatal(err)
	}
	if b, _ = ReadBrake(ctx, st, "production"); !b.On || b.Launches != 30 || !b.Since.Equal(now) {
		t.Errorf("brake %+v", b)
	}
	if b, _ = ReadBrake(ctx, st, "staging"); b.On {
		t.Error("another env sees the brake")
	}
}

func TestFailuresKeepNewest(t *testing.T) {
	ctx := context.Background()
	st := &provider.MemState{}
	t0 := time.Date(2026, 11, 24, 0, 0, 0, 0, time.UTC)
	for i := range MaxFailures + 5 {
		if err := AddFailure(ctx, st, "production", Failure{JobID: int64(i), At: t0.Add(time.Duration(i) * time.Minute), Reason: "quota"}); err != nil {
			t.Fatal(err)
		}
	}
	// The same job again replaces its entry.
	AddFailure(ctx, st, "production", Failure{JobID: 24, At: t0.Add(time.Hour), Reason: "no_capacity"})
	fs, err := ReadFailures(ctx, st, "production")
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != MaxFailures || fs[0].JobID != 24 || fs[0].Reason != "no_capacity" || fs[1].JobID != 23 {
		t.Fatalf("failures %d first %+v second %+v", len(fs), fs[0], fs[1])
	}
	if n := len(Since(fs, t0.Add(20*time.Minute))); n != 5 {
		t.Errorf("since: %d, want 5", n)
	}
}
