// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
)

// TestPrintRunChanges: jobvm trends and jobvm repos show print the changed
// workflows, or how much data is missing.
func TestPrintRunChanges(t *testing.T) {
	r := &consoleapi.RunChanges{From: "2026-12-18", To: "2026-12-24", BeforeFrom: "2026-12-11", BeforeTo: "2026-12-17", Same: 4, TooFew: 2, ByMarker: 1, Workflows: []consoleapi.RunChange{
		{Repo: "acme/web", Workflow: "e2e", Job: "shard", BeforeSeconds: 300, NowSeconds: 600.5, ChangePercent: 100.2, JobsBefore: 20, JobsNow: 30, MoreJobs: 2, ChangedNote: "The times of the steps are not known",
			Changed: []consoleapi.RunChangeFact{{What: "Cache hits", Before: "90 %", Now: "20 %"}, {What: "New \x1bdatabase", At: time.Date(2026, 12, 18, 9, 30, 0, 0, time.UTC), Marker: "m1"}}},
		{Repo: "acme/api", Workflow: "ci", Job: "test\x1b[31m", BeforeSeconds: 60, NowSeconds: 30, ChangePercent: -50, JobsBefore: 10, JobsNow: 11}}}
	var b bytes.Buffer
	printRunChanges(&b, r, true)
	for _, want := range []string{"2026-12-18 to 2026-12-24 against 2026-12-11 to 2026-12-17", "acme/web", "shard (+2)", "5m0s", "10m0.5s", "+100%", "-50%", "4 with no change", "2 with too few jobs", "1 with too few jobs after a change marker",
		"Changed at the same time (this is no proof of the cause):\n  acme/web, e2e, job shard\n    Cache hits: 90 %, now 20 %\n    Change marker of 2026-12-18 09:30 UTC: New ", "    The times of the steps are not known.\n"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("no %q in\n%s", want, b.String())
		}
	}
	if strings.Contains(b.String(), "\x1b") {
		t.Error("a control character of a job name is in the output")
	}
	b.Reset()
	printRunChanges(&b, &consoleapi.RunChanges{Missing: "The comparison needs 28 full days of jobs. JobVM has 19, so 9 days are missing"}, false)
	if !strings.Contains(b.String(), "9 days are missing.") || strings.Contains(b.String(), "None") {
		t.Errorf("missing data: %s", b.String())
	}
}

// TestMCPHiddenMarkers: get_cost and get_repos take ignore_markers. The list of
// the tools does not have it, so that the list stays short: the answer tells
// it.
func TestMCPHiddenMarkers(t *testing.T) {
	seen := 0
	for _, x := range mcpToolList(consoleapi.ScopeRead, false) {
		if x.Name == "get_cost" || x.Name == "get_repos" {
			seen++
			if props := x.Input["properties"].(map[string]any); props["ignore_markers"] != nil {
				t.Errorf("%s has the parameter in the list", x.Name)
			}
		}
	}
	if _, err := consoleapi.RepoSpec.ParseJSON([]byte(`{"ignore_markers":"all","repo":"acme/web"}`)); err != nil {
		t.Error(err)
	}
	if _, err := consoleapi.TrendsSpec.ParseJSON([]byte(`{"ignore_markers":"all"}`)); err != nil || seen != 2 || !strings.Contains(consoleapi.RunChangeRule, "ignore_markers") {
		t.Errorf("%v, %d tools", err, seen)
	}
}
