// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package plural writes a count with its noun: "1 job", "2 jobs".
package plural

import "strconv"

// N is n and the noun: one for 1, many for each other count.
func N(n int, one, many string) string { return strconv.Itoa(n) + " " + Of(n, one, many) }

// Of is only the word: one for 1, many for each other count.
func Of(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
