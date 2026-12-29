// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/consoleapi"
)

// TestJobsDaysAndCanary: the command and the MCP view tell the days and the
// hidden canary jobs.
func TestJobsDaysAndCanary(t *testing.T) {
	x := consoleapi.Jobs{View: "all", From: "2026-12-10", To: "2026-12-16", HiddenCanary: 3, NoEnd: 4, AtLeast: []string{"all"}, AtLeastWhy: "Many jobs ended after these days", Counts: consoleapi.JobCounts{All: 2}, Total: 2}
	for covers, want := range map[string][]string{
		"":                         {"2026-12-10 to 2026-12-16 (UTC)", "anary"},
		"2026-12-12 to 2026-12-16": {"2026-12-12 to 2026-12-16 (UTC)", "does not have the jobs of all days from 2026-12-10 to 2026-12-16"},
	} {
		x.Covers = covers
		var out bytes.Buffer
		printJobs(&out, common{name: "jobvm"}, x)
		b, _ := json.Marshal(x)
		v, err := jobsView(b, map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		view := v.Title + "\n" + strings.Join(v.Notes, "\n")
		for _, w := range want {
			if !strings.Contains(out.String(), w) || !strings.Contains(view, w) {
				t.Errorf("no %q in\n%s\nor\n%s", w, out.String(), view)
			}
		}
		if strings.Contains(out.String(), "last ") || strings.Contains(view, "last ") || !strings.Contains(out.String(), "Hidden canary jobs: 3.") || !strings.Contains(view, "3 canary jobs hidden") ||
			!strings.Contains(out.String(), "Many jobs ended after these days.") || !strings.Contains(view, "Many jobs ended after these days.") ||
			!strings.Contains(out.String(), "not in this list: 4.") || !strings.Contains(view, "4 jobs not in this list") {
			t.Errorf("text:\n%s\n%s", out.String(), view)
		}
	}
	b, _ := json.Marshal(consoleapi.Repo{Days: 7, HiddenCanary: 3})
	if v, err := repoView(b, nil); err != nil || !strings.Contains(v.Answer, "only canary jobs") {
		t.Errorf("a repository with only canary jobs: %v, %v", v, err)
	}
}

// TestSlowJobsNotKnown: while the console finds the slow jobs, the commands and
// the MCP view give no number of them.
func TestSlowJobsNotKnown(t *testing.T) {
	var b strings.Builder
	x := consoleapi.Jobs{Since: "7d", Unknown: []string{"slow"}, SlowWhy: consoleapi.FindingSlow}
	x.Counts.All = 9
	printJobs(&b, common{}, x)
	printRepo(&b, common{}, consoleapi.Repo{Days: 7, SlowWhy: consoleapi.FindingSlow, JobTotals: consoleapi.JobTotals{Repo: "acme/web", Jobs: 9}})
	out := b.String()
	if strings.Count(out, "? slow") != 1 || !strings.Contains(out, "slow ?") || strings.Count(out, consoleapi.FindingSlow) != 2 || strings.Contains(out, "Could not load") {
		t.Error(out)
	}
	raw, _ := json.Marshal(x)
	v, err := jobsView(raw, map[string]any{})
	if err != nil || !strings.Contains(strings.Join(v.Notes, " "), consoleapi.FindingSlow) {
		t.Errorf("%v %+v", err, v)
	}
}
