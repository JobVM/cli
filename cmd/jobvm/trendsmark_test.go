// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/consoleapi"
)

// TestTrendsMarkDays: the command, the view and the short data of MCP mark the
// day that counts only the jobs with a VM, not only the note.
func TestTrendsMarkDays(t *testing.T) {
	r := consoleapi.TrendReport{TwoCounts: true, Now: consoleapi.TrendStat{Jobs: 30, FailedPct: 10}, Before: consoleapi.TrendStat{Jobs: 40, FailedPct: 20, VMJobs: true},
		Daily: []consoleapi.TrendDay{{Day: "2026-12-20", TrendStat: consoleapi.TrendStat{Jobs: 17, VMJobs: true}}, {Day: "2026-12-21", TrendStat: consoleapi.TrendStat{Jobs: 13}}}}
	out, _, _, _, err := runAPI(t, r, "trends")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(out, "\n") {
		for name, star := range map[string]bool{"2026-12-20  ": true, "2026-12-21  ": false, "before  ": true, "this period  ": false} {
			if strings.HasPrefix(l, name) && strings.Contains(l, " *") != star {
				t.Errorf("the mark of %q", l)
			}
		}
	}
	if !strings.Contains(out, "17 *") || !strings.Contains(out, "\"*\": only the jobs with a VM") {
		t.Errorf("no mark in\n%s", out)
	}
	b, _ := json.Marshal(r)
	v, err := trendsView(b, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(v.Charts, func(c viewChart) bool { return c.Title == "Failed jobs" })
	if i < 0 || !slices.Equal(v.Charts[i].VMOnly, []int{0}) {
		t.Errorf("the charts: %+v", v.Charts)
	}
	if n := v.Tiles[2].Note; strings.Contains(n, "20.0") {
		t.Errorf("the view compares two counts: %q", n)
	}
	var d object
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatal(err)
	}
	shortCost(d, object{})
	if l := rows(d["daily"]); l[0]["vm_jobs"] != true || l[1]["vm_jobs"] != nil {
		t.Errorf("the short data: %v", l)
	}
}

// TestTrendsAllDaysMarked: when all days count only the jobs with a VM, one note
// tells it, and no row has a mark. The data keeps its fields.
func TestTrendsAllDaysMarked(t *testing.T) {
	vm := consoleapi.TrendStat{Jobs: 17, VMJobs: true}
	r := consoleapi.TrendReport{Now: vm, Before: vm, Daily: []consoleapi.TrendDay{{Day: "2026-12-20", TrendStat: vm}, {Day: "2026-12-21", Open: true, TrendStat: vm}}}
	out, _, _, _, err := runAPI(t, r, "trends")
	if err != nil || strings.Contains(out, "*") || strings.Count(out, "only the jobs with a VM") != 1 {
		t.Errorf("%v\n%s", err, out)
	}
	b, _ := json.Marshal(r)
	v, err := trendsView(b, map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range v.Charts {
		if len(c.VMOnly) > 0 {
			t.Errorf("the chart %+v", c)
		}
	}
	if strings.Count(v.Answer, "only the jobs with a VM") != 1 || strings.Count(string(b), `"vm_jobs":true`) != 4 {
		t.Errorf("%q\n%s", v.Answer, b)
	}
}
