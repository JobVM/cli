// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The doctor check gcp.pool-advisor (docs/warm-pool.md, "Pool advisor").
// It reads the advice that the controller writes once an hour from the
// job arrival history (internal/poolpredict; the stored form is in internal/poolwire). It never fails.

import (
	"context"
	"fmt"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/poolwire"
	"github.com/jobvm/cli/provider"
)

func (c *Checker) poolAdvisor(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	bucket := c.F.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		return skip("no JOBVM_STATE_BUCKET: the doctor cannot read the pool advice")
	}
	st := apiState{API: c.API, Bucket: bucket, Prefix: "state/"}
	s, ok, err := poolwire.ReadAdvice(ctx, st, c.F.Get("JOBVM_ENV", "production"))
	if err != nil {
		r := c.stateErr("pool advice state", err)
		if r.Status == provider.Fail {
			r.Status = provider.Warn
		}
		return r
	}
	if !ok {
		return skip("no pool advice yet: the controller writes it once an hour (controller version with the pool advisor)")
	}
	return PoolAdvisorResult(s, c.now())
}

// PoolAdvisorResult turns the stored advice into the doctor result. The
// status is PASS: advice is not a fault. A pool that max_usd_month makes
// smaller than its size gives WARN.
func PoolAdvisorResult(s poolwire.Snapshot, now time.Time) provider.Result {
	n := 0
	for _, a := range s.Advice {
		if a.Enable {
			n++
		}
	}
	var r provider.Result
	switch {
	case len(s.Advice) == 0:
		r = skip("the job history has no machine shape with a price yet")
	case n == 0:
		r = pass("no warm pool pays off for the %d machine shapes of the history", len(s.Advice))
	default:
		r = pass("A warm pool can make jobs start faster for %d of %d machine sizes", n, len(s.Advice))
	}
	if len(s.Limits) > 0 {
		r = warn("raise max_usd_month of the pool, or set a smaller size, a shorter schedule or a cheaper machine",
			"max_usd_month makes %d warm pools smaller than their size (see the details)", len(s.Limits))
		for _, l := range s.Limits {
			r.Details = append(r.Details, l.Text())
		}
	}
	r.Details = append(r.Details, fmt.Sprintf("advice written %s ago; value of a waited minute %.2f USD (JOBVM_POOL_ADVISOR_MINUTE_USD)",
		core.Short(now.Sub(s.At)), s.MinuteUSD))
	for _, a := range s.Advice {
		src := "default"
		if a.Measured {
			src = "measured"
		}
		r.Details = append(r.Details, fmt.Sprintf("%s (%.0f jobs/week, %d weeks, no-pool p90 %.0f s %s)", a.Text(), a.JobsPerWeek, a.Weeks, a.NoPoolP90S, src))
	}
	return r
}
