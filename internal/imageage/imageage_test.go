// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package imageage

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fakeSource struct {
	imgs  []Image
	err   error
	calls int
}

func (f *fakeSource) Images(context.Context) ([]Image, error) {
	f.calls++
	return f.imgs, f.err
}

func TestTrackerAgesAndInterval(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	src := &fakeSource{imgs: []Image{
		{Family: "jobvm-runner-ubuntu-2404", Name: "jobvm-runner-ubuntu-2404-20261109", Created: now.Add(-14 * 24 * time.Hour)},
		{Family: "jobvm-runner-ubuntu-2404-full", Name: "full-old", Created: now.Add(-40 * 24 * time.Hour)},
		{Family: "jobvm-runner-ubuntu-2404-full", Name: "full-new", Created: now.Add(-36 * time.Hour)},
		{Family: "", Name: "no-family", Created: now},
	}}
	tr := &Tracker{Source: src, Now: func() time.Time { return now }}
	if err := tr.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	ls := tr.Lines()
	if len(ls) != 2 || ls[0].Family != "jobvm-runner-ubuntu-2404" || ls[0].AgeDays != 14 ||
		ls[1].Image != "full-new" || ls[1].AgeDays != 1.5 {
		t.Fatalf("lines %+v", ls)
	}
	// The age grows between two reads; no read before the interval.
	now = now.Add(5 * time.Hour)
	_ = tr.Tick(context.Background())
	if src.calls != 1 {
		t.Fatalf("reads %d", src.calls)
	}
	if got := tr.Lines()[0].AgeDays; got < 14.2 || got > 14.21 {
		t.Errorf("age %v", got)
	}
	// A read with an error keeps the families that it could not read.
	now = now.Add(2 * time.Hour)
	src.imgs, src.err = []Image{{Family: "jobvm-runner-ubuntu-2404", Name: "new", Created: now}}, errors.New("denied")
	if err := tr.Tick(context.Background()); err == nil {
		t.Fatal("no error")
	}
	ls = tr.Lines()
	if src.calls != 2 || len(ls) != 2 || ls[0].Image != "new" || ls[0].AgeDays != 0 || ls[1].Image != "full-new" {
		t.Fatalf("lines after an error %+v", ls)
	}
}

func TestNilTracker(t *testing.T) {
	var tr *Tracker
	if tr.Tick(context.Background()) != nil || tr.Lines() != nil {
		t.Error("nil tracker")
	}
}
