// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
)

var updateDemo = flag.Bool("update-demo", false, "write the report of gcp.quota-headroom for the demo console")

// demoReport is the report that the tests and the demo of the console show.
const demoReport = "../../../internal/console/testdata/quota-headroom.json"

// longHeadroom sets an install with seven quotas that skip launch options and
// six quotas with a high peak use. Three quotas are in both lists.
func longHeadroom(f *fakeAPI) {
	line := func(region, metric string, limit, peak float64) quotaforecast.Line {
		return quotaforecast.Line{Region: region, Metric: metric, Limit: limit, Peak: peak, Forecast: peak, Headroom: 1 - peak/limit, Warn: true}
	}
	skips := map[string]*quotawire.Skip{}
	skip := func(region, metric string, limit, per float64, n int) {
		skips[region+"/"+metric] = &quotawire.Skip{Region: region, Metric: metric, Limit: limit, PerVM: per, Count: n, Last: now.Add(-time.Hour / 2),
			Names: map[string]quotawire.SkipName{"jobvm-1": {Need: per, At: now.Add(-time.Hour / 2)}, "jobvm-2": {Need: per, At: now.Add(-time.Hour / 2)}}}
	}
	skip(reg, "C4D_CPUS", 24, 4, 1289)
	skip(reg, "C3D_CPUS", 24, 4, 655)
	skip(reg, "IN_USE_ADDRESSES", 50, 1, 412)
	skip("us-east1", "C4D_CPUS", 24, 4, 251)
	skip(reg, "N2D_CPUS", 64, 4, 118)
	skip("us-east1", "IN_USE_ADDRESSES", 8, 1, 74)
	skip("us-east1", "N4_CPUS", 32, 4, 12)
	setHeadroom(f, []quotaforecast.Line{line(reg, "C4D_CPUS", 24, 20), line(reg, "IN_USE_ADDRESSES", 50, 49), line(reg, "INSTANCES", 100, 91),
		line(reg, "N2D_CPUS", 64, 60), line(reg, "T2D_CPUS", 24, 22), line(reg, "SSD_TOTAL_GB", 2048, 1700)}, skips)
}

func quotaWaitEvent(job, quotas string) map[string]any {
	return map[string]any{"timestamp": ts(time.Hour), "severity": "WARNING", "jsonPayload": map[string]any{
		"jobvm_event": 1, "event": "launch.skip", "reason": "quota_wait", "install": "jobvm", "job_id": job, "details": map[string]any{"quotas": quotas}}}
}

func TestQuotaHeadroomLong(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	longHeadroom(f)
	logs := func(es ...any) { f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": es}) }
	check := func(headline, first string, sev provider.Severity) provider.Result {
		t.Helper()
		r := runCheck(t, c, "gcp.quota-headroom")
		if n := utf8.RuneCountInString(r.Reason); n < 900 {
			t.Errorf("the reason has %d characters: this is not the long case", n)
		}
		if r.Headline != headline || r.Impact == "" || len(r.Steps) == 0 {
			t.Errorf("headline %q, impact %q, steps %q", r.Headline, r.Impact, r.Steps)
		}
		if len(r.Items) != 10 { // 7 + 6 - 3
			t.Fatalf("%d items, want one for each quota: %+v", len(r.Items), r.Items)
		}
		seen := map[string]bool{}
		for _, it := range r.Items {
			if seen[it.ID] || it.Now == "" || it.Want == "" || it.Problem == "" || it.Command == "" || len(it.Problem) > 90 {
				t.Errorf("item %+v", it)
			}
			seen[it.ID] = true
		}
		if it := r.Items[0]; it.ID != first || it.Severity != sev {
			t.Errorf("first item %+v, want %s %s", it, first, sev)
		}
		items := slices.Clone(r.Items)
		for i := range items {
			items[i].Command = "" // its text is for Google
		}
		all, _ := json.Marshal([]any{items, r.Steps, r.Headline, r.Impact})
		for _, bad := range []string{"168h", "of 1 addresses", "launch option", "bursts"} {
			if strings.Contains(string(all), bad) {
				t.Errorf("the short form has %q", bad)
			}
		}
		return r
	}

	// Jobs waited: their quota is the first, and a family quota that made no
	// job wait stays low.
	logs(quotaWaitEvent("1", "IN_USE_ADDRESSES us-central1"), quotaWaitEvent("2", "IN_USE_ADDRESSES us-central1, C4D_CPUS us-central1"),
		quotaWaitEvent("2", "IN_USE_ADDRESSES us-central1"), quotaWaitEvent("3", "IN_USE_ADDRESSES us-central1"))
	r := check("3 jobs waited for quota in the last 24 h", "IN_USE_ADDRESSES us-central1", provider.High)
	if it := r.Items[0]; it.Problem != "3 jobs waited for this quota in the last 24 h." || it.Now != "50" || it.UsedPct != 98 || it.Name != "IP addresses" || it.Where != reg {
		t.Errorf("first item %+v", it)
	}
	if it := r.Items[1]; it.ID != "C4D_CPUS us-central1" || it.Severity != provider.High {
		t.Errorf("second item %+v", it)
	}
	if it := r.Items[9]; it.Severity != provider.Low {
		t.Errorf("last item %+v", it)
	}

	// Google refused the start of a VM: the job waited too.
	fail := quotaWaitEvent("9", "")
	fail["jsonPayload"].(map[string]any)["event"], fail["jsonPayload"].(map[string]any)["reason"] = "launch.fail", "quota"
	logs(fail)
	if r := runCheck(t, c, "gcp.quota-headroom"); r.Headline != "1 job waited for quota in the last 24 h" {
		t.Errorf("a refused start: headline %q", r.Headline)
	}

	// The log cannot be read: the check says that it does not know.
	f.set("POST", loggingAPI+"entries:list", &HTTPError{Code: 403, Msg: "no"})
	r = check("9 quotas are full at times or nearly full", "IN_USE_ADDRESSES us-central1", provider.Medium)
	if !strings.Contains(r.Items[0].Problem, "Not known") {
		t.Errorf("unknown waits: %+v", r.Items[0])
	}

	// No job waited: the demo of the console shows this one.
	logs()
	r = check("No job waited for quota in the last 24 h, but 3 quotas are nearly full", "IN_USE_ADDRESSES us-central1", provider.Medium)
	rep := core.Report{ID: "gcp.quota-headroom", Title: "Quota headroom forecast", Result: r}
	core.Complete(&rep)
	got, err := json.MarshalIndent(rep, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	needSourceRepo(t)
	if *updateDemo {
		if err := os.MkdirAll(filepath.Dir(demoReport), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(demoReport, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if want, err := os.ReadFile(demoReport); err != nil || string(want) != string(got) {
		t.Errorf("the demo report is old (%v): go test ./providers/gcp/doctor -run TestQuotaHeadroomLong -args -update-demo", err)
	}
}

// A quota with a request that waits, and one that Google increased, have a
// note in place of the command.
func TestHeadroomRowNote(t *testing.T) {
	h := quotawire.Hint{Region: reg, Metric: "C4D_CPUS", Limit: 24, PerVM: 4, Fits: 6, Ask: 28, Count: 3}
	q := BurstRequest(h)
	for _, tc := range []struct {
		d    Decision
		note string
		want string
	}{
		{Decision{Pending: "a", Note: "x"}, "You asked Google already", "28 vCPU"},
		{Decision{Unknown: true, Note: "x"}, "not known now", "28 vCPU"},
		{Decision{Note: "the limit is 500 now"}, "gave more already", ""},
	} {
		x := headroomRow(q, quotaforecast.Line{}, h, tc.d, quotaWaits{Known: true}, proj)
		if x.Command != "" || !strings.Contains(x.Note, tc.note) || x.Want != tc.want || x.Severity != provider.Low {
			t.Errorf("%+v: %+v", tc.d, x.Item)
		}
	}
}

func TestWindowText(t *testing.T) {
	for in, want := range map[string]string{"168h0m0s": "7 days", "24h0m0s": core.Short(24 * time.Hour), "x": "x"} {
		if got := windowText(in); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

// The shape of a real install in 4 regions: options skipped thousands of
// times, a peak over the limit, and quotas of disk space.
func TestQuotaHeadroomRealShape(t *testing.T) {
	f, c := poolChecker(t, envKV("JOBVM_STATE_BUCKET", "ab"))
	var lines []quotaforecast.Line
	line := func(region, metric string, limit, peak float64) {
		h := 1 - peak/limit
		lines = append(lines, quotaforecast.Line{Region: region, Metric: metric, Limit: limit, Peak: peak, Forecast: peak, Headroom: h, Warn: h < 0.2})
	}
	skips := map[string]*quotawire.Skip{}
	skip := func(region, metric string, limit, per float64, n int) {
		skips[region+"/"+metric] = &quotawire.Skip{Region: region, Metric: metric, Limit: limit, PerVM: per, Count: n, Last: now.Add(-time.Hour / 2),
			Names: map[string]quotawire.SkipName{"jobvm-1": {Need: per, At: now.Add(-time.Hour / 2)}}}
	}
	skip(reg, "IN_USE_ADDRESSES", 50, 1, 26498)
	skip(reg, "C3D_CPUS", 128, 8, 8332)
	skip(reg, "C4D_CPUS", 24, 2, 4240)
	skip(reg, "N2D_CPUS", 16, 2, 3454)
	skip(reg, "T2D_CPUS", 24, 4, 3045)
	skip("us-west1", "SSD_TOTAL_GB", 2400, 75, 2931)
	skip("us-west1", "HDB_TOTAL_GB", 500, 75, 2349)
	line("europe-west1", "IN_USE_ADDRESSES", 50, 0)
	line(reg, "C4D_CPUS", 24, 24)
	line(reg, "HDB_TOTAL_GB", 4096, 1350)
	line(reg, "IN_USE_ADDRESSES", 50, 49)
	line(reg, "N2D_CPUS", 16, 16)
	line(reg, "T2D_CPUS", 24, 30)
	line("us-east1", "C4D_CPUS", 72, 66)
	line("us-west1", "HDB_TOTAL_GB", 500, 450)
	setHeadroom(f, lines, skips)
	f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": []any{}})
	r := runCheck(t, c, "gcp.quota-headroom")
	var got []string
	for _, it := range r.Items {
		if it.Command == "" || strings.Contains(it.Command, "  of the limit") || it.Want == "" || it.Problem == "" {
			t.Errorf("item %+v", it)
		}
		got = append(got, strings.Join([]string{it.Name, it.Where, string(it.Severity), it.Now, it.Want, it.Problem}, "|"))
	}
	t.Log(r.Headline, "\n", strings.Join(got, "\n"))
	if len(got) != 8 {
		t.Errorf("%d items, want one for each quota that is full or nearly full", len(got))
	}
}
