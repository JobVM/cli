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
	return sorted[rank(len(sorted), q)]
}

// rank is the index of the q quantile in n sorted values (n > 0).
func rank(n int, q float64) int {
	if math.IsNaN(q) {
		q = 0
	}
	return int(max(1, min(math.Ceil(q*float64(n)), float64(n)))) - 1
}

// Of is Sorted for values in any order. It does not change v.
func Of[T cmp.Ordered](v []T, q float64) T {
	if len(v) == 0 {
		return Sorted(v, q)
	}
	return nth(slices.Clone(v), rank(len(v), q))
}

// nth returns the value at index k of the sorted order of s. It changes
// the order of s. It sorts only the part that has the value, so the work
// is linear in the length (a full sort took 20 % of the CPU time of the
// optimizer tests). After too many steps, it sorts the rest.
func nth[T cmp.Ordered](s []T, k int) T {
	for step := 0; len(s) > 32 && step < 64; step++ {
		// The median of three is the pivot.
		a, p, b := s[0], s[len(s)/2], s[len(s)-1]
		if cmp.Less(p, a) {
			a, p = p, a
		}
		if cmp.Less(b, p) {
			p = larger(a, b)
		}
		// s[:lt] < p, s[lt:gt] == p, s[gt:] > p
		lt, i, gt := 0, 0, len(s)
		for i < gt {
			switch c := cmp.Compare(s[i], p); {
			case c < 0:
				s[lt], s[i] = s[i], s[lt]
				lt++
				i++
			case c > 0:
				gt--
				s[i], s[gt] = s[gt], s[i]
			default:
				i++
			}
		}
		switch {
		case k < lt:
			s = s[:lt]
		case k < gt:
			return s[k]
		default:
			s, k = s[gt:], k-gt
		}
	}
	slices.Sort(s)
	return s[k]
}

// larger is the larger value of a and b in the sort order (NaN first).
func larger[T cmp.Ordered](a, b T) T {
	if cmp.Less(a, b) {
		return b
	}
	return a
}
