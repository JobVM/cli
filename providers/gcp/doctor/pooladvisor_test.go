// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/poolwire"
	"github.com/jobvm/cli/provider"
)

func TestPoolAdvisorResult(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	s := poolwire.Snapshot{At: now.Add(-20 * time.Minute), MinuteUSD: 1, Advice: []poolwire.Advice{
		{Key: "type:n2-standard-2/spot", Enable: true, Mode: "suspend", Size: 2, Hours: "Mon-Fri 08-18 UTC", CostUSDMonth: 3.5, GainP90S: 33, JobsPerWeek: 400, Weeks: 2, NoPoolP90S: 61},
		{Key: "type:c4a-standard-4/spot", Reason: "no jobs in the history"},
	}}
	r := PoolAdvisorResult(s, now)
	if r.Status != provider.Pass || !strings.Contains(r.Reason, "1 of 2") {
		t.Fatalf("result: %+v", r)
	}
	all := strings.Join(r.Details, "\n")
	for _, w := range []string{"20m", "enable a pool of 2 in mode suspend during Mon-Fri 08-18 UTC; expected cost 3.50 USD/month; expected p90 start gain 33 s", "c4a-standard-4/spot: no pool"} {
		if !strings.Contains(all, w) {
			t.Errorf("details miss %q:\n%s", w, all)
		}
	}
	// A pool that max_usd_month makes smaller: WARN with the reason.
	s.Limits = []poolwire.Limit{{Pool: "default", Size: 1, Limit: 0, MaxUSDMonth: 10, SizeUSD: 12.71}}
	r = PoolAdvisorResult(s, now)
	if r.Status != provider.Warn || r.Fix == "" || !strings.Contains(strings.Join(r.Details, "\n"), "pool default: max_usd_month 10.00 allows 0 of 1 VMs; 1 VMs need max_usd_month 12.71 or more") {
		t.Errorf("limit: %+v", r)
	}
	if r := PoolAdvisorResult(poolwire.Snapshot{At: now}, now); r.Status != provider.Skip {
		t.Errorf("empty: %+v", r)
	}
}
