// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// keysPanic panics at the first question of the writer for the item keys.
type keysPanic struct {
	provider.MemState
	n atomic.Int32
}

func (s *keysPanic) ItemKeys() bool {
	if s.n.Add(1) == 1 {
		panic("store: bug")
	}
	return false
}

// A panic of the writer of the counts is the error of each count that
// waits. The next count works.
func TestWriterPanic(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c := &Counter{Store: &keysPanic{}}
	if _, err := c.add(ctx, "shard", "2026-12", "j1", "", 10); err == nil || !strings.Contains(err.Error(), "a fault in JobVM") {
		t.Errorf("error %v; want the panic", err)
	}
	if dup, err := c.add(ctx, "shard", "2026-12", "j1", "", 10); dup || err != nil {
		t.Errorf("the next count: %v, %v", dup, err)
	}
}
