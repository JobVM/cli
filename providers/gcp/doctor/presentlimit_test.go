// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
)

func TestPresentLimitsDecide(t *testing.T) {
	k := QuotaKey{ID: "N2D-CPUS-per-project-region", Region: reg}
	lim := func(v float64) []quotaforecast.Limit {
		return []quotaforecast.Limit{{Region: reg, Metric: "N2D_CPUS", Limit: v}}
	}
	pref := func(granted float64, detail string, pending bool, dims map[string]string) []QuotaPref {
		return []QuotaPref{{ID: "b", QuotaID: k.ID, Dims: dims, Preferred: 900, Granted: granted, UpdateTime: now.Add(time.Minute), HasGranted: !pending, StateDetail: detail, Reconciling: pending}}
	}
	before := func(ps []QuotaPref) []QuotaPref {
		ps[0].UpdateTime = now.Add(-time.Hour)
		return ps
	}
	here := map[string]string{"region": reg}
	old, newer, ancient := now.Add(-time.Hour), now, now.Add(-25*time.Hour)
	for _, tc := range []struct {
		name     string
		forecast []quotaforecast.Limit
		fcRead   time.Time
		view     []quotaforecast.Limit
		viewRead time.Time
		prefs    []QuotaPref
		prefErr  error
		live     float64 // 0: no live read
		note     string  // "" is a command
	}{
		{name: "known and smaller", forecast: lim(64)},
		{name: "known 0", forecast: lim(0)},
		{name: "smaller only in the view", view: lim(64)},
		{name: "equal", forecast: lim(68), note: "the limit is 68 now"},
		{name: "larger", forecast: lim(500), note: "the limit is 500 now"},
		{name: "-1 in the forecast", forecast: lim(-1), note: "no limit now"},
		{name: "1e18 in the forecast", forecast: lim(1e18), note: "no limit now"},
		{name: "-1 in the view", view: lim(-1), note: "no limit now"},
		{name: "500 only in the view", view: lim(500), note: "the limit is 500 now"},
		{name: "the view is newer and larger", forecast: lim(64), fcRead: old, view: lim(500), viewRead: newer, note: "the limit is 500 now"},
		{name: "the view is newer and smaller", forecast: lim(500), fcRead: old, view: lim(64), viewRead: newer},
		{name: "the forecast is newer", forecast: lim(500), fcRead: newer, view: lim(64), viewRead: old, note: "the limit is 500 now"},
		{name: "granted more", forecast: lim(64), prefs: pref(500, "", false, here), note: "the limit is 500 now"},
		{name: "granted -1", forecast: lim(64), prefs: pref(-1, "", false, here), note: "no limit now"},
		{name: "granted less", forecast: lim(64), prefs: pref(60, "denied", false, here)},
		{name: "granted without a region", forecast: lim(64), prefs: pref(500, "", false, nil)},
		{name: "granted without a region, no limit read", prefs: pref(500, "", false, nil), note: unknownLimit},
		{name: "granted more, no limit read", prefs: pref(500, "", false, here), note: "the limit is 500 now"},
		{name: "granted before the read", forecast: lim(64), prefs: before(pref(500, "", false, here))},
		{name: "granted more, live limit", live: 50, prefs: pref(500, "", false, here)},
		{name: "live limit and a larger stored limit", live: 50, forecast: lim(500)},
		{name: "no live limit", live: -1, forecast: lim(64), note: "no limit now"},
		{name: "no requests read, limit 1 h old", forecast: lim(64), fcRead: old, prefErr: errors.New("HTTP 403")},
		{name: "no requests read, limit 3 h old", forecast: lim(64), fcRead: now.Add(-3 * time.Hour), prefErr: errors.New("HTTP 403"), note: unknownLimit},
		{name: "requests read, limit 3 h old", forecast: lim(64), fcRead: now.Add(-3 * time.Hour)},
		{name: "granted in another region", forecast: lim(64), prefs: pref(500, "", false, map[string]string{"region": "us-east1"})},
		{name: "granted less, limit not known", prefs: pref(60, "", false, here), note: unknownLimit},
		{name: "pending", forecast: lim(64), prefs: pref(0, "", true, here), note: "request b: pending"},
		{name: "read more than 24 h ago", forecast: lim(64), fcRead: ancient, note: unknownLimit},
		{name: "not known", note: unknownLimit},
		{name: "only another quota known", forecast: []quotaforecast.Limit{{Region: reg, Metric: "INSTANCES", Limit: 5}}, note: unknownLimit},
	} {
		if tc.fcRead.IsZero() {
			tc.fcRead = now
		}
		if tc.viewRead.IsZero() {
			tc.viewRead = now
		}
		p := NewPresentLimits(tc.prefs, tc.prefErr, quotaforecast.Snapshot{Limits: tc.forecast, Read: tc.fcRead}, quotawire.Snapshot{Limits: tc.view, Read: tc.viewRead}, now)
		if tc.live != 0 {
			p.AddLive(k, tc.live)
		}
		d := p.Decide(QuotaRequest{Key: k, Value: 68, PrefID: "new"})
		if d.Print != (tc.note == "") || !strings.Contains(d.Note, tc.note) {
			t.Errorf("%s: %+v, want note %q", tc.name, d, tc.note)
		}
		if d.Unknown != (tc.note == unknownLimit) {
			t.Errorf("%s: unknown %v", tc.name, d.Unknown)
		}
	}
	// The request that exists gives its ID.
	p := NewPresentLimits(pref(60, "denied", false, here), nil, quotaforecast.Snapshot{Limits: lim(64), Read: now}, quotawire.Snapshot{}, now)
	if d := p.Decide(QuotaRequest{Key: k, Value: 68, PrefID: "new"}); !d.Request.Existing || d.Request.PrefID != "b" {
		t.Errorf("existing request: %+v", d)
	}
}
