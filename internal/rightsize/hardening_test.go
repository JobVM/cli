// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package rightsize

import (
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/span30"
)

func TestAnalyzeNilPricesDoesNotPanic(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var rs []events.Record
	for i := range 20 {
		r := rec("acme/app", "test", "c3d-standard-8", 8, 32768, 100, 1024, 60_000, true)
		r.Time = now.Add(-time.Duration(i) * 24 * time.Hour)
		rs = append(rs, r)
	}
	rep := Analyze(rs, span30.Last(now, 30*24*time.Hour), nil)
	if len(rep.Suggestions) != 1 {
		t.Fatalf("got %d suggestions, want 1", len(rep.Suggestions))
	}
}
