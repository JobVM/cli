// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/texttable"
)

// In a terminal of 80 columns, no table line is wider, and the line below
// the table names the columns that are not there. No amount has a "$".
func TestTablesAt80Columns(t *testing.T) {
	old := texttable.Columns
	t.Cleanup(func() { texttable.Columns = old })
	name := strings.Repeat("a-long-name/", 3)
	now := time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)
	usd := 3.52
	jobs := consoleapi.Jobs{Jobs: []consoleapi.JobRow{{Repo: name, CostUSD: &usd, StartedAt: now, EndedAt: now}}}
	for _, c := range []struct{ columns, longest int }{{0, 1000}, {80, 80}} {
		texttable.Columns = c.columns
		var out bytes.Buffer
		printJobs(&out, common{}, jobs)
		s := out.String()
		if strings.Contains(s, "$") || strings.Contains(s, "P50") || strings.Contains(s, "Not shown: ") != (c.columns == 80) {
			t.Errorf("%d columns:\n%s", c.columns, s)
		}
		_, table, _ := strings.Cut(s, "\n\n")
		table, _, _ = strings.Cut(table, "Not shown")
		if !strings.Contains(table, "REPOSITORY") {
			t.Errorf("no table in:\n%s", s)
		}
		for l := range strings.SplitSeq(table, "\n") {
			if len(l) > c.longest {
				t.Errorf("%d columns: a line of %d: %s", c.columns, len(l), l)
			}
		}
	}
	// The width does not change the JSON.
	texttable.Columns = 80
	if b, err := json.Marshal(jobs); err != nil || strings.Contains(string(b), "Not shown") {
		t.Errorf("%s %v", b, err)
	}
}
