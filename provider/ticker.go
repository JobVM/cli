// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"time"
)

// Ticker is the generic in-process Scheduler. It calls tick once at the
// start and then every Interval. A tick that runs long delays the next
// tick; ticks never overlap.
type Ticker struct {
	Interval time.Duration
}

// Run implements Scheduler.
func (t Ticker) Run(ctx context.Context, tick func(ctx context.Context)) {
	iv := t.Interval
	if iv <= 0 {
		iv = time.Minute
	}
	tm := time.NewTicker(iv)
	defer tm.Stop()
	for {
		tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tm.C:
		}
	}
}
