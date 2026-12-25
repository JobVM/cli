// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The value to ask Google for a quota. Three facts can need more of one
// quota: the planned peak (Needs), the largest use of 7 days with its reserve
// (the forecast) and the jobs that waited in a burst (the quota view of the
// launcher). The value is the largest of the three on all pages, in the checks
// and in "jobvm quota".

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
)

// QuotaUse is what the controller stored about the use of the quotas.
type QuotaUse struct {
	Forecast quotaforecast.Snapshot
	View     quotawire.Snapshot
}

// ReadQuotaUse reads the stored use of an environment. A part that cannot be
// read is empty: gcp.quota-headroom shows the error.
func ReadQuotaUse(ctx context.Context, st provider.StateStore, env string) QuotaUse {
	var u QuotaUse
	if raw, _, err := st.Get(ctx, quotaforecast.StateKey(env)); err != nil || json.Unmarshal(raw, &u.Forecast) != nil {
		u.Forecast = quotaforecast.Snapshot{}
	}
	if raw, _, err := st.Get(ctx, quotawire.StateKey(env)); err != nil || json.Unmarshal(raw, &u.View) != nil {
		u.View = quotawire.Snapshot{}
	}
	return u
}

// QuotaUseOf is ReadQuotaUse for the install f, from its state bucket.
func QuotaUseOf(ctx context.Context, api API, f *Facts) QuotaUse {
	bucket := f.Get("JOBVM_STATE_BUCKET", "")
	if f.Service == nil || bucket == "" {
		return QuotaUse{}
	}
	return ReadQuotaUse(ctx, apiState{API: api, Bucket: bucket, Prefix: "state/"}, f.Get("JOBVM_ENV", "production"))
}

// requests are the requests for the quotas that were full or nearly full.
func (u QuotaUse) requests(now time.Time) []QuotaRequest {
	return headroomRequests(lowRequests(u.Forecast.Current(now)), quotawire.Hints(u.View, now))
}

// lowRequests are the requests of the forecast lines above the threshold.
func lowRequests(fc quotaforecast.Snapshot) (out []QuotaRequest) {
	for _, l := range fc.Lines {
		if l.Warn && fc.Threshold > 0 {
			out = append(out, lowRequest(l, fc.Threshold))
		}
	}
	return out
}

// SetUse adds the stored use of the quotas to the report: the requests of the
// report then have the larger value.
func (r *QuotaReport) SetUse(u QuotaUse, now time.Time) { r.seen = u.requests(now) }

// planned are the requests for the quotas below the planned peak.
func (r *QuotaReport) planned() []QuotaRequest {
	var out []QuotaRequest
	for _, l := range r.Lines {
		if l.Ask > 0 && l.Ask > l.Limit {
			out = append(out, peakRequest(l, r.Need.Config.PeakJobs))
		}
	}
	return out
}

// raise returns base, with the larger value for each quota that is also in
// more. It adds no quota to base.
func raise(base, more []QuotaRequest) []QuotaRequest {
	out := slices.Clone(base)
	for i := range out {
		for _, m := range more {
			if m.Key == out[i].Key && m.Value > out[i].Value {
				out[i].Value, out[i].Justification = m.Value, m.Justification
			}
		}
	}
	return out
}

// quotaReport is the quota report of a region of the install, with the stored
// use. The checks of one run share it.
func (c *Checker) quotaReport(ctx context.Context, region string) (*QuotaReport, error) {
	v, err := c.memo("quota-report "+region, func() (any, error) {
		f, home := c.F, region == c.F.Region
		if !home {
			f = f.ForRegion(region)
		}
		rep, err := QuotaReportOf(ctx, c.API, f, c.now, home && c.F.Service != nil)
		if err != nil {
			return nil, err
		}
		use, _ := c.memo("quota-use", func() (any, error) { return QuotaUseOf(ctx, c.API, c.F), nil })
		if u, ok := use.(QuotaUse); ok {
			rep.SetUse(u, c.now())
		}
		return rep, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*QuotaReport), nil
}

// raiseToPeak gives each request at least the value of the planned peak, as
// gcp.quota and "jobvm quota" do. An error: a peak is not known.
func (c *Checker) raiseToPeak(ctx context.Context, reqs []QuotaRequest) ([]QuotaRequest, error) {
	if len(reqs) == 0 || c.API == nil {
		return reqs, nil
	}
	regions := []string{c.F.Region}
	for _, r := range c.F.OverflowRegions() {
		if r != c.F.Region && slices.ContainsFunc(reqs, func(q QuotaRequest) bool { return q.Key.Region == r }) {
			regions = append(regions, r)
		}
	}
	var bad error
	for _, r := range regions {
		rep, err := c.quotaReport(ctx, r)
		if err != nil {
			bad = err
			continue
		}
		reqs = raise(reqs, rep.planned())
	}
	return reqs, bad
}
