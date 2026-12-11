// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cost

// Tests of the record of a VM that ran no job: the other VM of a hedge
// pair (GCE regression of dev190, 2026-12-04, finding 1).

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// The record has the VM cost, but no GitHub-hosted price, and the flag
// survives the log line.
func TestUnusedRecord(t *testing.T) {
	c := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	j := Job{JobID: 42, VM: "jobvm-42-h", Repo: "acme/web", Arch: "x64", CPU: 2,
		Rate: Rate{VMHour: 0.06}, Created: c, Deleted: c.Add(2 * time.Minute), JobSeconds: 90, Unused: true}
	rec := j.Record()
	if !rec.Unused || rec.GitHubMinutes != 0 || rec.GitHubUSD != 0 || !near(rec.USD, 0.002) || rec.Job != "42" {
		t.Errorf("unused record %+v; want the VM cost and no GitHub price", rec)
	}
	j.Unused = false
	if r := j.Record(); r.Unused || r.GitHubMinutes != 2 {
		t.Errorf("job record %+v; want 2 GitHub minutes", r)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info(LogMessage, LogArgs(rec, j.Rate.Hourly())...)
	var fields map[string]any
	if err := json.Unmarshal(buf.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if got, ok := FromFields(rec.Time, fields); !ok || !got.Unused {
		t.Errorf("parsed %+v %v; want unused", got, ok)
	}
	// A line of an older controller has no key: a job record.
	if got, _ := FromFields(rec.Time, map[string]any{"msg": LogMessage, "usd": 0.1}); got.Unused {
		t.Error("a line with no unused key parsed as unused")
	}
}

// A report adds the VM cost of an unused record, but not a job, a
// GitHub-hosted price or a job with no equivalent.
func TestBuildReportUnused(t *testing.T) {
	since := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
	until := since.Add(7 * 24 * time.Hour)
	rs := append(recs(), provider.CostRecord{Time: since.Add(time.Hour), Job: "9", Repo: "acme/web", Workflow: "ci",
		Seconds: 360, USD: 0.02, Unused: true})
	rep, err := Build(rs, nil, ByRepo, "", since, until)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total.Jobs != 3 || !near(rep.Total.USD, 0.47) || !near(rep.Total.GitHubUSD, 1.08) || !near(rep.Total.VMHours, 6360.0/3600) ||
		rep.NoEquivalent != 1 || rep.UnusedVMs != 1 {
		t.Errorf("total %+v, no equivalent %d, unused %d; want 3 jobs, 0.47 USD, 1.08 GitHub USD, 1.77 VM hours, 1, 1",
			rep.Total, rep.NoEquivalent, rep.UnusedVMs)
	}
	var buf bytes.Buffer
	if err := rep.WriteText(&buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "1 VM(s) ran no job") {
		t.Errorf("the text has no unused line:\n%s", buf.String())
	}
}
