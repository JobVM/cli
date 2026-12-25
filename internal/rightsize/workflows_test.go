// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package rightsize

import (
	"fmt"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/span30"
)

// namedRec is a small job: name is the workflow name of the webhook, and
// path the workflow file ("": an older event).
func namedRec(i int, name, path string) events.Record {
	r := rec("acme/web", "test", "n2d-standard-8", 8, 32768, 150, 5120, 3_600_000, false)
	r.Time, r.Workflow = until.Add(-time.Duration(i+1)*5*time.Hour), name
	if path != "" {
		r.Details["workflow_path"] = path
	}
	return r
}

func analyzeNamed(rs []events.Record) Report {
	return Analyze(rs, span30.Last(until, 14*24*time.Hour), fakePrices)
}

// A workflow with "run-name: Focused tests ${{ github.ref_name }}" has
// another name in each run. All runs are one group, and it gets its
// suggestion. An older event has no file, and takes it from a newer event
// with the same name.
func TestRunNameIsOneWorkflow(t *testing.T) {
	const file = ".github/workflows/focused.yml"
	var rs []events.Record
	for i := range 6 {
		rs = append(rs, namedRec(i, fmt.Sprintf("Focused tests branch-%d", i), file+"@refs/heads/main"))
	}
	rs = append(rs, namedRec(8, "Focused tests branch-3", ""), namedRec(9, "Focused tests gone", ""))
	rep := analyzeNamed(rs)
	if rep.Jobs != 8 || rep.Groups != 2 {
		t.Fatalf("%d jobs in %d groups, want 8 in 2: %+v", rep.Jobs, rep.Groups, rep.Suggestions)
	}
	s := rep.Suggestions[0]
	if s.Jobs != 7 || s.Workflow != "focused.yml" || s.WorkflowPath != file || s.RunNames != 6 || s.WorkflowKey() != file || s.SuggestCPU != 2 {
		t.Errorf("file group %+v", s)
	}
	if s = rep.Suggestions[1]; s.Jobs != 1 || s.Workflow != "Focused tests gone" || s.WorkflowKey() != "Focused tests gone" {
		t.Errorf("a name that no newer event has: %+v", s)
	}
}

// A workflow with one name keeps the name as its key, with and without the
// file in the events: the ID of its findings must not change. The same is
// true for two files with the same name.
func TestStableNameKeepsKey(t *testing.T) {
	for name, paths := range map[string][]string{
		"no file": {"", ""}, "file": {".github/workflows/ci.yml", ".github/workflows/ci.yml"},
		"new event has the file": {".github/workflows/ci.yml", ""}, "two files": {".github/workflows/ci.yml", ".github/workflows/ci-2.yml"},
	} {
		var rs []events.Record
		for i := range 6 {
			rs = append(rs, namedRec(i, "CI", paths[i%2]))
		}
		rep := analyzeNamed(rs)
		if rep.Groups != 1 || rep.Suggestions[0].WorkflowKey() != "CI" || rep.Suggestions[0].Workflow != "CI" || rep.Suggestions[0].WorkflowPath != paths[0] || rep.Suggestions[0].RunNames != 0 {
			t.Errorf("%s: %+v", name, rep.Suggestions)
		}
	}
}
