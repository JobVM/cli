// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"net/http"
	"testing"
	"time"
)

func TestRateLimitRetryAfterClamped(t *testing.T) {
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	h := http.Header{"Retry-After": {"999999999999999999"}}
	limited, until := rateLimited(http.StatusTooManyRequests, h, "", now)
	if !limited {
		t.Fatal("expected rate limited")
	}
	if !until.After(now) {
		t.Fatalf("Retry-After wrapped/invalid: until=%v, now=%v", until, now)
	}
	if until.Sub(now) > 25*time.Hour {
		t.Fatalf("Retry-After not clamped: delta=%v", until.Sub(now))
	}
}
