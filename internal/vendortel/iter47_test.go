// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"math"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/jobend"
)

func TestIter47Guards(t *testing.T) {
	k := DayKey("prod", "1969-12-31")
	if strings.Contains(k, "/day/-") {
		t.Fatalf("negative day slot in %q", k)
	}
	got := phasesOf(map[string]any{
		jobend.DetailPhases: map[string]any{
			TimelinePhases[0]: math.Inf(1),
			TimelinePhases[1]: math.NaN(),
			TimelinePhases[2]: float64(42),
		},
	})
	if len(got) != 1 || got[TimelinePhases[2]] != 42 {
		t.Fatalf("phasesOf = %v", got)
	}
	if s := satAdd(math.MaxInt64, math.MaxInt64, MaxBytes); s != MaxBytes {
		t.Fatalf("satAdd overflow = %d, want %d", s, MaxBytes)
	}
}
