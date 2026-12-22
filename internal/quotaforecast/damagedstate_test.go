// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package quotaforecast

import (
	"context"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/damagetest"
	"github.com/jobvm/cli/provider"
)

type fixedLimits []Limit

func (f fixedLimits) Limits(context.Context) ([]Limit, error) { return f, nil }

func TestDamagedForecast(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	damagetest.CheckNoPanic(t, func(st provider.StateStore) {
		f := &Forecaster{Store: st, Source: fixedLimits{{Region: "r1", Metric: "CPUS", Limit: 4, Usage: 4, HasUsage: true}}, Now: func() time.Time { return now }}
		for range 2 {
			_ = f.Tick(context.Background(), []Usage{{Region: "r1", Metric: "CPUS", Amount: 4}})
		}
	})
}
