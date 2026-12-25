// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
)

// One quota has one value to ask for: in gcp.quota and gcp.quota-headroom
// (Checks, MCP), in the table and the list of the page Quotas, and in "jobvm
// quota plan" and "request". On 2026-12-24 Checks asked for 38 vCPUs, and the
// page Quotas for 28.
func TestOneQuotaValue(t *testing.T) {
	for _, tc := range []struct {
		name        string
		forecast    float64 // the largest use of 7 days
		waited      int     // VMs of 2 vCPUs that waited in a burst
		want        string
		largest     string // a word of the reason that Google gets
		onlyPlanned bool
	}{
		{"the planned peak", 14, 1, "20", "planned peak", false},
		{"the use of 7 days", 60, 1, "75", "peak use of 7 days", false},
		{"a burst", 14, 40, "96", "bursts of", false},
		{"nothing seen", 0, 0, "20", "planned peak", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
			f.set("GET", computeAPI+"projects/p1/regions/us-central1", map[string]any{"quotas": []any{
				map[string]any{"metric": "N2D_CPUS", "limit": 16, "usage": 2},
				map[string]any{"metric": "INSTANCES", "limit": 240, "usage": 1},
				map[string]any{"metric": "SSD_TOTAL_GB", "limit": 20480, "usage": 450}}})
			if !tc.onlyPlanned {
				s := &quotawire.Skip{Region: reg, Metric: "N2D_CPUS", Limit: 16, PerVM: 2, Count: 5, Last: now.Add(-time.Hour / 2), Names: map[string]quotawire.SkipName{}}
				for i := range tc.waited {
					s.Names["jobvm-"+num(float64(i))] = quotawire.SkipName{Need: 2, At: s.Last}
				}
				setHeadroom(f, []quotaforecast.Line{{Region: reg, Metric: "N2D_CPUS", Limit: 16, Peak: tc.forecast, Forecast: tc.forecast, Warn: true}},
					map[string]*quotawire.Skip{reg + "/N2D_CPUS": s})
			}
			got := map[string]string{} // the place: the value and the command
			item := func(place string, its []provider.Item) {
				for _, it := range its {
					if it.ID == "N2D_CPUS us-central1" {
						got[place] = it.Want + " " + it.Command
					}
				}
			}
			item("gcp.quota", runCheck(t, c, "gcp.quota").Items)
			if !tc.onlyPlanned {
				r := runCheck(t, c, "gcp.quota-headroom")
				item("gcp.quota-headroom", r.Items)
				if !strings.Contains(r.Reason, "request "+tc.want+" (") {
					t.Errorf("the reason has another value: %s", r.Reason)
				}
			}
			// The page Quotas and "jobvm quota" make the report in this way.
			rep, err := QuotaReportOf(t.Context(), f, c.F, c.now, true)
			if err != nil {
				t.Fatal(err)
			}
			use := QuotaUseOf(t.Context(), f, c.F)
			rep.SetUse(use, now)
			for _, q := range rep.Requests() {
				if q.Key == KeyForMetric(reg, "N2D_CPUS") {
					got["jobvm quota"] = num(q.Value) + " " + q.Command("p1", "")
				}
			}
			if !tc.onlyPlanned {
				var its []provider.Item
				for _, q := range FullQuotas(t.Context(), f, c.F, rep, use, now) {
					its = append(its, q.Item)
				}
				item("the page Quotas", its)
			}
			if n := map[bool]int{false: 4, true: 2}[tc.onlyPlanned]; len(got) != n {
				t.Fatalf("%d places, want %d: %v", len(got), n, got)
			}
			for place, s := range got {
				if !strings.HasPrefix(s, tc.want+" ") || !strings.Contains(s, "--preferred-value="+tc.want+" ") || !strings.Contains(s, tc.largest) {
					t.Errorf("%s: %q, want %s (%s)", place, s, tc.want, tc.largest)
				}
			}
		})
	}
}
