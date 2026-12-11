// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package quantile has the nearest-rank quantile that the report
// packages use (jobend, rightsize, poolpredict). One function gives one
// rule for all reports.
package quantile

import (
	"cmp"
	"math"
	"slices"
)

// Sorted returns the q quantile (0 to 1) of sorted values with the
// nearest-rank method. An empty slice gives the zero value. A q out of
// range gives the first or the last value.
func Sorted[T cmp.Ordered](sorted []T, q float64) T {
	var zero T
	if len(sorted) == 0 {
		return zero
	}
	if math.IsNaN(q) {
		q = 0
	}
	rank := math.Ceil(q * float64(len(sorted)))
	i := int(max(1, min(rank, float64(len(sorted))))) - 1
	return sorted[i]
}

// Of is Sorted for values in any order. It does not change v.
func Of[T cmp.Ordered](v []T, q float64) T {
	s := slices.Clone(v)
	slices.Sort(s)
	return Sorted(s, q)
}
