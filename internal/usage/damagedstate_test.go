// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

import (
	"context"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/damagetest"
	"github.com/jobvm/cli/provider"
)

func TestDamagedWarnState(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	damagetest.Check(t, func(st provider.StateStore) {
		_, _ = (&Counter{Store: st, Env: "production", TTL: -1}).WarnOnce(context.Background(), "80", now)
	})
}
