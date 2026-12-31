// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package workerpoolwire

import (
	"math"
	"testing"
)

func TestIter49OverflowAfterBound(t *testing.T) {
	c := Config{Pools: []PoolConfig{{
		Name:          "pool1",
		TokenSHA256:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		OverflowAfter: math.MaxInt,
	}}}
	if err := c.Validate(); err == nil {
		t.Fatal("Validate accepted overflowing OverflowAfter")
	}
	if got := secs(math.MaxInt, 0); got != math.MaxInt64 {
		t.Fatalf("secs(MaxInt) = %v, want MaxInt64", got)
	}
}
