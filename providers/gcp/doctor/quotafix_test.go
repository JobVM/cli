// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
)

func detailWith(r provider.Result, sub string) string {
	i := slices.IndexFunc(r.Details, func(d string) bool { return strings.Contains(d, sub) })
	if i < 0 {
		return ""
	}
	return r.Details[i]
}

func setHeadroom(f *fakeAPI, lines []quotaforecast.Line, skips map[string]*quotawire.Skip) {
	var limits, view []quotaforecast.Limit
	for _, l := range lines {
		limits = append(limits, quotaforecast.Limit{Region: l.Region, Metric: l.Metric, Limit: l.Limit})
	}
	for _, s := range skips {
		view = append(view, quotaforecast.Limit{Region: s.Region, Metric: s.Metric, Limit: s.Limit})
	}
	b, _ := json.Marshal(quotaforecast.Snapshot{Read: now.Add(-20 * time.Minute), Threshold: 0.8, Window: "168h0m0s", Lines: lines, Limits: limits})
	f.set("GET", stateURL(quotaforecast.StateKey("production")), string(b))
	b, _ = json.Marshal(quotawire.Snapshot{Read: now.Add(-time.Hour), Limits: view, Skips: skips})
	f.set("GET", stateURL(quotawire.StateKey("production")), string(b))
}

func quotaPrefJSON(id, quotaID, preferred, granted, state string, pending bool, dims map[string]any) map[string]any {
	return map[string]any{"name": "projects/p1/locations/global/quotaPreferences/" + id, "service": "compute.googleapis.com",
		"quotaId": quotaID, "dimensions": dims, "reconciling": pending,
		"updateTime":  ts(0),
		"quotaConfig": map[string]any{"preferredValue": preferred, "grantedValue": granted, "stateDetail": state}}
}

// The fix of gcp.quota-headroom must solve each quota of the reason:
// "jobvm quota request" asks for the planned peak only.
func TestQuotaHeadroomFix(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	skip := func(metric string, limit float64) *quotawire.Skip {
		return &quotawire.Skip{Region: reg, Metric: metric, Limit: limit, PerVM: 4, Count: 5, Last: now.Add(-time.Hour / 2)}
	}
	setHeadroom(f, []quotaforecast.Line{
		// 90 + 10 = 100 of 100: 125 brings the peak to 80 %.
		{Region: reg, Metric: "INSTANCES", Limit: 100, Peak: 90, Other: 10, Forecast: 100, Headroom: 0, Warn: true},
		{Region: reg, Metric: "N2D_CPUS", Limit: 64, Peak: 60, Forecast: 60, Headroom: 0.06, Warn: true},
		{Region: reg, Metric: "SSD_TOTAL_GB", Limit: 4096, Peak: 10, Forecast: 10, Headroom: 0.99},
	}, map[string]*quotawire.Skip{reg + "/C4D_CPUS": skip("C4D_CPUS", 24), reg + "/N2D_CPUS": skip("N2D_CPUS", 64)})
	r := runCheck(t, c, "gcp.quota-headroom")
	for sub, value := range map[string]string{
		"ask for INSTANCES us-central1 = 125: ": "--quota-id=INSTANCES-per-project-region --preferred-value=125",
		// One command for a quota that is in both lists, with the larger value.
		"ask for N2D-CPUS us-central1 = 75: ": "--preferred-value=75",
		" = 28: ":                             "vm_family=C4D",
	} {
		if d := detailWith(r, sub); !strings.Contains(d, value) {
			t.Errorf("no command %q with %q in %q", sub, value, r.Details)
		}
	}
	if n := strings.Count(strings.Join(r.Details, "\n"), "gcloud quotas"); n != 3 {
		t.Errorf("%d commands, want 3: %q", n, r.Details)
	}
	if !strings.Contains(r.Fix, `"ask for" line`) || !strings.Contains(r.Fix, "max_vms") {
		t.Errorf("fix %q", r.Fix)
	}

	// A request that waits needs no second request, and a denied one is an
	// update of the same preference.
	f.set("GET", quotasAPI+"projects/p1/locations/global/quotaPreferences", map[string]any{"quotaPreferences": []any{
		quotaPrefJSON("a", "INSTANCES-per-project-region", "200", "", "", true, map[string]any{"region": reg}),
		quotaPrefJSON("b", "N2D-CPUS-per-project-region", "128", "64", "Quota request denied", false, map[string]any{"region": reg}),
	}})
	r = runCheck(t, c, "gcp.quota-headroom")
	if detailWith(r, "ask for INSTANCES") != "" || detailWith(r, "request a: pending, asked 200") == "" {
		t.Errorf("pending: %q", r.Details)
	}
	if d := detailWith(r, "ask for N2D-CPUS"); !strings.Contains(d, "gcloud quotas preferences update b ") {
		t.Errorf("denied: %q", d)
	}
	f.set("GET", quotasAPI+"projects/p1/locations/global/quotaPreferences", map[string]any{"quotaPreferences": []any{
		quotaPrefJSON("a", "INSTANCES-per-project-region", "200", "", "", true, map[string]any{"region": reg})}})
	setHeadroom(f, []quotaforecast.Line{{Region: reg, Metric: "INSTANCES", Limit: 100, Forecast: 100, Peak: 100, Warn: true}}, nil)
	if r = runCheck(t, c, "gcp.quota-headroom"); !strings.HasPrefix(r.Fix, "wait for the answer of Google to the request a") {
		t.Errorf("only pending: fix %q", r.Fix)
	}
}

// gcp.quota: QUOTA_EXCEEDED with a plan that fits. The fix names an open
// request only when there is one, and never the doctor flag --max-vms.
func TestQuotaFixNoRequest(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("POST", loggingAPI+"entries:list", quotaFake().resp["POST "+loggingAPI+"entries:list"])
	prefs := func(pending bool) {
		f.set("GET", quotasAPI+"projects/p1/locations/global/quotaPreferences", map[string]any{"quotaPreferences": []any{
			quotaPrefJSON("jobvm-n2d", "N2D-CPUS-per-project-region", "900", "500", "Quota request denied", pending, map[string]any{"region": reg})}})
	}
	prefs(false)
	r := runCheck(t, checker(t, f, srv, nil), "gcp.quota")
	want(t, r, provider.Warn, "QUOTA_EXCEEDED 2 times")
	if strings.Contains(r.Fix, "--max-vms") || strings.Contains(r.Fix, "wait for") ||
		!strings.HasPrefix(r.Fix, "no action if the jobs start in time") || !strings.Contains(r.Fix, "max_vms in main.tf") || !strings.Contains(r.Fix, "jobvm-n2d") {
		t.Errorf("no open request: fix %q", r.Fix)
	}
	prefs(true)
	r = runCheck(t, checker(t, f, srv, nil), "gcp.quota")
	if !strings.Contains(r.Fix, "wait for the answer of Google to the request jobvm-n2d") {
		t.Errorf("open request: fix %q", r.Fix)
	}
}

// The text output names 3 quotas, and the JSON reason names each of them.
func TestQuotaHeadroomBrief(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	skips := map[string]*quotawire.Skip{}
	for i, m := range []string{"C4D_CPUS", "N2D_CPUS", "C3D_CPUS", "T2D_CPUS", "N2_CPUS"} {
		skips[reg+"/"+m] = &quotawire.Skip{Region: reg, Metric: m, Limit: 24, PerVM: 4, Count: 50 - i, Last: now.Add(-time.Hour / 2)}
	}
	setHeadroom(f, []quotaforecast.Line{{Region: reg, Metric: "INSTANCES", Limit: 100, Peak: 100, Forecast: 100, Warn: true}}, skips)
	r := runCheck(t, c, "gcp.quota-headroom")
	want := "quotas limit bursts (24 h): C4D us-central1, N2D us-central1, C3D us-central1 and 2 more; the peak of the last 7d would use more than 80% of INSTANCES us-central1"
	if r.Brief != want {
		t.Errorf("brief %q\nwant  %q", r.Brief, want)
	}
	if !strings.Contains(r.Reason, "N2 quota in us-central1") {
		t.Errorf("reason %q", r.Reason)
	}
}

// The hints stay for 24 h. After Google gave more, the old value would
// lower the quota: no command.
func TestQuotaHeadroomNoLowerRequest(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	line := quotaforecast.Line{Region: reg, Metric: "N2D_CPUS", Limit: 64, Peak: 60, Forecast: 60, Headroom: 0.06, Warn: true}
	for granted, asks := range map[string]bool{"500": false, "80": false, "75": false, "74": true} {
		setHeadroom(f, []quotaforecast.Line{line}, nil) // asks for 75
		f.set("GET", quotasAPI+"projects/p1/locations/global/quotaPreferences", map[string]any{"quotaPreferences": []any{
			quotaPrefJSON("b", "N2D-CPUS-per-project-region", granted, granted, "", false, map[string]any{"region": reg})}})
		r := runCheck(t, c, "gcp.quota-headroom")
		if got := detailWith(r, "gcloud") != ""; got != asks {
			t.Errorf("granted %s: command %v, details %q", granted, got, r.Details)
		}
		if !asks && (!strings.HasPrefix(r.Fix, "no action") || detailWith(r, "the limit is "+granted+" now") == "") {
			t.Errorf("granted %s: fix %q details %q", granted, r.Fix, r.Details)
		}
	}
	// An increase without a request (in the console): the forecast has the
	// new limit, and the hint still has the old one.
	f.set("GET", quotasAPI+"projects/p1/locations/global/quotaPreferences", map[string]any{})
	setHeadroom(f, []quotaforecast.Line{{Region: reg, Metric: "N2D_CPUS", Limit: 500, Peak: 60, Forecast: 60, Headroom: 0.88}},
		map[string]*quotawire.Skip{reg + "/N2D_CPUS": {Region: reg, Metric: "N2D_CPUS", Limit: 64, PerVM: 4, Count: 5, Last: now.Add(-time.Hour)}})
	if r := runCheck(t, c, "gcp.quota-headroom"); detailWith(r, "gcloud") != "" || detailWith(r, "the limit is 500 now") == "" {
		t.Errorf("new limit: %q", r.Details)
	}
}

// Without the list of the requests, the check says so.
func TestQuotaRequestReadError(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	setHeadroom(f, []quotaforecast.Line{{Region: reg, Metric: "INSTANCES", Limit: 100, Peak: 100, Forecast: 100, Warn: true}}, nil)
	for _, code := range []int{403, 429} {
		f.set("GET", quotasAPI+"projects/p1/locations/global/quotaPreferences", &HTTPError{Code: code, Msg: strings.Repeat("long ", 80)})
		for _, id := range []string{"gcp.quota-headroom", "gcp.quota"} {
			d := detailWith(runCheck(t, c, id), "cannot read the quota requests: ")
			if !strings.Contains(d, strconv.Itoa(code)) || len(d) > 200 {
				t.Errorf("%s %d: %q", id, code, d)
			}
		}
	}
}

// A controller of 1.2.1 keeps old days in the state, and a wrong clock can
// add a future one. The check uses neither.
func TestQuotaHeadroomOldDay(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	day := func(d int) string { return now.AddDate(0, 0, d).Format(time.DateOnly) }
	b, _ := json.Marshal(quotaforecast.Snapshot{Read: now, Threshold: 0.8, Window: "168h0m0s",
		Days:   map[string]map[string]float64{day(-20): {reg + "/CPUS": 64}, day(-1): {reg + "/CPUS": 8}, day(90): {reg + "/CPUS": 64}},
		Limits: []quotaforecast.Limit{{Region: reg, Metric: "CPUS", Limit: 64}},
		Lines:  []quotaforecast.Line{{Region: reg, Metric: "CPUS", Limit: 64, Peak: 64, PeakDay: day(-20), Forecast: 64, Warn: true}}})
	f.set("GET", stateURL(quotaforecast.StateKey("production")), string(b))
	want(t, runCheck(t, c, "gcp.quota-headroom"), provider.Pass, "peak 8 ("+day(-1)+")")
}

// No read has the present limit: one line and no command. 9 hints and a
// failed limit read: the text output still shows each read error.
func TestQuotaHeadroomUnknownLimit(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	skips := map[string]*quotawire.Skip{}
	for i, m := range []string{"C4D_CPUS", "N2D_CPUS", "C3D_CPUS", "T2D_CPUS", "N2_CPUS", "C3_CPUS", "N4A_CPUS", "C4A_CPUS", "INSTANCES"} {
		skips[reg+"/"+m] = &quotawire.Skip{Region: reg, Metric: m, Limit: 24, PerVM: 4, Count: 50 - i, Last: now.Add(-time.Hour / 2)}
	}
	b, _ := json.Marshal(quotawire.Snapshot{Skips: skips})
	f.set("GET", stateURL(quotawire.StateKey("production")), string(b))
	b, _ = json.Marshal(quotaforecast.Snapshot{Read: now, Threshold: 0.8, Window: "168h0m0s", Error: "HTTP 403",
		Limits: []quotaforecast.Limit{{Region: reg, Metric: "INSTANCES", Limit: 24}, {Region: reg, Metric: "CPUS", Limit: 24}},
		Lines:  []quotaforecast.Line{{Region: reg, Metric: "CPUS", Limit: 24, Headroom: 1}}})
	f.set("GET", stateURL(quotaforecast.StateKey("production")), string(b))
	r := runCheck(t, c, "gcp.quota-headroom")
	if n := strings.Count(strings.Join(r.Details, "\n"), "gcloud"); n != 1 {
		t.Errorf("%d commands, want 1 (INSTANCES): %q", n, r.Details)
	}
	if d := detailWith(r, unknownLimit); !strings.Contains(d, "C4D") || !strings.Contains(r.Fix, "Cloud console") {
		t.Errorf("unknown %q fix %q", d, r.Fix)
	}
	var out strings.Builder
	core.WriteText(&out, "", []core.Report{{ID: "x", Result: r}}, false)
	for _, w := range []string{"last limit read failed: HTTP 403", unknownLimit, "cannot read the quota requests", "ask for INSTANCES"} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("the text has no %q:\n%s", w, out.String())
		}
	}
}
