// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"testing"

	"github.com/jobvm/cli/internal/events"
)

// TestWaitOf: a job with a runner swap has no github_webhook phase. Its wait
// is known, and it counts.
func TestWaitOf(t *testing.T) {
	ph := map[string]any{PhaseQueueTask: 1000.0, PhaseVMInsert: 9000.0, PhaseJob: 60_000.0}
	for _, x := range []struct {
		reason   events.Reason
		duration int64
		want     int64
	}{{events.Partial, 385_000, 385_000}, {events.Partial, 0, 0}, {events.Complete, 0, 10_000}, {events.Complete, 11_000, 11_000}, {events.Partial, 1, 1}} {
		if got := WaitOf(events.Record{Event: string(events.JobTimeline), Reason: string(x.reason), Duration: x.duration, Details: map[string]any{DetailPhases: ph}}); got != x.want {
			t.Errorf("%s %d: %d, want %d", x.reason, x.duration, got, x.want)
		}
	}
}
