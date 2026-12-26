// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package spend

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

// A panic of the writer of the spend is the error of each add that waits.
// The next add works.
func TestWriterPanic(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	now := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	l := &Ledger{Store: &keysPanic{}, TTL: time.Hour}
	if err := l.Add(ctx, now, "acme", 1, 1); err == nil || !strings.Contains(err.Error(), "a fault in JobVM") {
		t.Errorf("error %v; want the panic", err)
	}
	if err := l.Add(ctx, now, "acme", 2, 1); err != nil {
		t.Errorf("the next add: %v", err)
	}
	if tot, err := l.Totals(ctx, now); err != nil || tot.DayUSD != 2 {
		t.Errorf("totals %+v, %v; want 2", tot, err)
	}
}
