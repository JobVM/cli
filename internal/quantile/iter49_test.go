// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quantile

import (
	"math"
	"testing"
)

func TestIter49BinsNonFinite(t *testing.T) {
	var bs Bins
	bs = bs.Add(math.NaN())
	bs = bs.Add(math.Inf(1))
	bs = bs.Add(math.Inf(-1))
	bs = bs.Add(1)
	bs = bs.Add(10)
	if bs.Count() != 2 {
		t.Fatalf("Count = %d, want 2", bs.Count())
	}
	if got := bs.Quantile(math.NaN()); got != bs.Quantile(0) {
		t.Fatalf("Quantile(NaN) = %v, want %v", got, bs.Quantile(0))
	}
	if got := bs.Quantile(1.5); got != bs.Quantile(1) {
		t.Fatalf("Quantile(1.5) = %v, want %v", got, bs.Quantile(1))
	}
	if got := (Bins{}).Quantile(0.5); got != 0 {
		t.Fatalf("empty Quantile = %v, want 0", got)
	}
}
