// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

// The parsers of JOBVM_GITHUB_RESERVE_PCT and JOBVM_GITHUB_OPTIONAL_PCT.
// The controller (cmd/controller) and the doctor check gcp.github-budget
// (providers/gcp/doctor/githubbudget.go) use the same functions, so the
// doctor tells the value that the controller uses.

import (
	"fmt"
	"strconv"
)

// ReserveConfig reads JOBVM_GITHUB_RESERVE_PCT: the share of the GitHub
// rate limit of each installation that low-priority calls may not use
// (reserve.go). Default 10; 0 turns the reserve off. The value is not
// trimmed: " 5" is an error.
func ReserveConfig(getenv func(string) string) (int, error) {
	v := getenv("JOBVM_GITHUB_RESERVE_PCT")
	if v == "" {
		return DefaultReservePercent, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 50 {
		return 0, fmt.Errorf("JOBVM_GITHUB_RESERVE_PCT: want 0 to 50, got %q", v)
	}
	return n, nil
}

// OptionalConfig reads JOBVM_GITHUB_OPTIONAL_PCT: the floor of the
// GitHub budget guard (server/ghbudget.go). Below this share of the
// limit of each installation of an owner, the controller skips its
// optional GitHub steps (the swap checks and the free list). Default 20
// (or reservePct when it is larger); 0 turns the guard off; else 1 to 80
// and not below the reserve, so the optional steps stop before the
// low-priority calls. strconv.Atoi parses the value: "00" and "+0" are 0
// (off), and the value is not trimmed.
func OptionalConfig(getenv func(string) string, reservePct int) (int, error) {
	v := getenv("JOBVM_GITHUB_OPTIONAL_PCT")
	if v == "" {
		return max(DefaultOptionalPercent, reservePct), nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 80 || (n > 0 && n < reservePct) {
		return 0, fmt.Errorf("JOBVM_GITHUB_OPTIONAL_PCT: want 0 (off) or %d to 80 (not below JOBVM_GITHUB_RESERVE_PCT), got %q", max(reservePct, 1), v)
	}
	return n, nil
}
