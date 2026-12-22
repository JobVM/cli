// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"
)

// TestEventFilterNames: one name gives an equal test; several names
// with a comma give one OR test.
func TestEventFilterNames(t *testing.T) {
	since := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	if f := EventFilter(Origin{}, "jobvm", since, "job.usage"); !strings.HasSuffix(f, ` AND jsonPayload.event="job.usage"`) {
		t.Errorf("one name: %s", f)
	}
	if f := EventFilter(Origin{}, "jobvm", since, "vm.preempted,run.paths"); !strings.HasSuffix(f, ` AND jsonPayload.event=("vm.preempted" OR "run.paths")`) {
		t.Errorf("two names: %s", f)
	}
	if f := EventFilter(Origin{}, "jobvm", since, ""); strings.Contains(f, "jsonPayload.event") {
		t.Errorf("no name: %s", f)
	}
}

// TestEventRangeFilter: an end time adds a test with the nanoseconds;
// a zero end time gives the filter of EventFilter.
func TestEventRangeFilter(t *testing.T) {
	since := time.Date(2026, 11, 13, 0, 0, 0, 0, time.UTC)
	until := time.Date(2026, 11, 14, 1, 2, 3, 4005, time.UTC)
	f := EventRangeFilter(Origin{}, "jobvm", since, until, "job.usage")
	if !strings.Contains(f, `timestamp>="2026-11-13T00:00:00Z" AND timestamp<="2026-11-14T01:02:03.000004005Z" AND jsonPayload.event="job.usage"`) {
		t.Errorf("range: %s", f)
	}
	if f, g := EventRangeFilter(Origin{}, "jobvm", since, time.Time{}, "job.usage"), EventFilter(Origin{}, "jobvm", since, "job.usage"); f != g || strings.Contains(f, "timestamp<=") {
		t.Errorf("no end: %s, want %s", f, g)
	}
}
