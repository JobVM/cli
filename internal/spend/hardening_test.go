// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package spend

import (
	"math"
	"testing"
)

func TestMinInt64ShardNonNegative(t *testing.T) {
	id := int64(math.MinInt64)
	idx := int(uint64(id) % uint64(Shards))
	if idx < 0 || idx >= Shards {
		t.Fatalf("shard index %d out of [0, %d)", idx, Shards)
	}
}
