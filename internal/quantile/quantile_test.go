// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quantile

import (
	"math"
	"testing"
)

func TestSorted(t *testing.T) {
	v := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	cases := []struct {
		q    float64
		want int64
	}{{0, 1}, {0.1, 1}, {0.5, 5}, {0.9, 9}, {0.95, 10}, {1, 10}, {2, 10}, {-1, 1}, {math.NaN(), 1}, {math.Inf(1), 10}}
	for _, c := range cases {
		if got := Sorted(v, c.q); got != c.want {
			t.Errorf("Sorted(%v) = %d, want %d", c.q, got, c.want)
		}
	}
	if Sorted([]float64(nil), 0.5) != 0 {
		t.Error("empty")
	}
}

func TestOf(t *testing.T) {
	v := []float64{3, 1, 2}
	if got := Of(v, 0.5); got != 2 {
		t.Errorf("Of = %v", got)
	}
	if v[0] != 3 {
		t.Error("Of changed v")
	}
}
