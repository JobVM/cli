// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

import (
	"math"
	"slices"
	"testing"
)

func TestCrossedNoOverflow(t *testing.T) {
	if got := Crossed(0, math.MaxInt64); got != nil {
		t.Fatalf("Crossed(0, MaxInt64) = %v, want nil", got)
	}
	if got := Crossed(1, math.MaxInt64); got != nil {
		t.Fatalf("Crossed(1, MaxInt64) = %v, want nil", got)
	}
	if got := Crossed(math.MaxInt64, math.MaxInt64); !slices.Equal(got, Thresholds) {
		t.Fatalf("Crossed(MaxInt64, MaxInt64) = %v, want %v", got, Thresholds)
	}
	if got := Crossed(80, 100); !slices.Equal(got, []int{80}) {
		t.Fatalf("Crossed(80, 100) = %v, want [80]", got)
	}
}
