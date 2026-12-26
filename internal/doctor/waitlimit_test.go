// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestQuotaWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if QuotaWait(t.Context(), time.Second) {
			t.Error("a wait without a limit")
		}
		notes := 0
		ctx := WithQuotaWait(t.Context(), func(time.Duration) { notes++ })
		if WithQuotaWait(ctx, nil) != ctx {
			t.Error("a second limit for one command")
		}
		// 4 reads wait together: 30 s, not 120 s.
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if !QuotaWait(ctx, 30*time.Second) {
					t.Error("no wait")
				}
			})
		}
		wg.Wait()
		if notes != 1 || time.Since(start) != 30*time.Second {
			t.Errorf("%d notes, %s", notes, time.Since(start))
		}
		// The limit is for all reads of the command: 45 s are left.
		if QuotaWait(ctx, 46*time.Second) || !QuotaWait(ctx, 45*time.Second) || QuotaWait(ctx, time.Second) || time.Since(start) != MaxQuotaWait {
			t.Errorf("the waits took %s", time.Since(start))
		}
		// A cancel ends the wait at once.
		start = time.Now()
		c, cancel := context.WithCancel(WithQuotaWait(t.Context(), nil))
		time.AfterFunc(2*time.Second, cancel)
		if QuotaWait(c, 20*time.Second) || time.Since(start) != 2*time.Second {
			t.Errorf("after the cancel: %s", time.Since(start))
		}
	})
}

// TestWithWaitEnd: no wait ends after the time of the call, also when the
// reads before it, or a pause, used the time.
func TestWithWaitEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		notes := 0
		ctx := WithWaitEnd(WithQuotaWait(t.Context(), func(time.Duration) { notes++ }), 45*time.Second)
		time.Sleep(20 * time.Second) // reads
		if PauseFits(ctx, 26*time.Second) || QuotaWait(ctx, 26*time.Second) || !PauseFits(ctx, 25*time.Second) {
			t.Error("a wait ends after 45 s")
		}
		if !QuotaWait(ctx, 20*time.Second) || QuotaWait(ctx, 10*time.Second) || !QuotaWait(ctx, 5*time.Second) || notes != 2 {
			t.Errorf("waits after 20 s of reads: %d notes", notes)
		}
	})
}
