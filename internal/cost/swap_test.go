// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cost

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

var swapEnd = time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

// swapRecord is the VM of the job 1 of acme/web, on which the job 2 of
// acme/api ran.
func swapRecord() provider.CostRecord {
	return Job{JobID: 1, VM: "jobvm-1", Repo: "acme/web", Workflow: "ci_web", WorkflowName: "CI web", Arch: "x64", CPU: 4,
		Rate: Rate{VMHour: 0.6}, Created: swapEnd.Add(-10 * time.Minute), Deleted: swapEnd, JobSeconds: 300, StartSeconds: 20,
		WorkflowPath: ".github/workflows/api.yml", Ran: &provider.CostJob{Job: "2", Repo: "acme/api", Workflow: "api", WorkflowName: "API"}}.Record()
}

// logged gives the JSON fields of the log line of a record.
func logged(t *testing.T, r provider.CostRecord) map[string]any {
	t.Helper()
	m := map[string]any{}
	for a := LogArgs(r, 0.6); len(a) > 0; a = a[2:] {
		m[a[0].(string)] = a[1]
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	m = nil
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSwapRecord(t *testing.T) {
	r := swapRecord()
	if r.Job != "2" || r.Repo != "acme/api" || r.Workflow != "api" || r.WorkflowName != "API" || r.JobSeconds != 300 {
		t.Errorf("the record is not of the job that ran: %+v", r)
	}
	f := logged(t, r)
	for k, want := range map[string]any{"job": "1", "repo": "acme/web", "workflow": "ci_web", "workflow_name": "CI web", "workflow_path": "", "start_seconds": 0.0, "job_seconds": 0.0,
		"ran_job": "2", "ran_repo": "acme/api", "ran_workflow": "api", "ran_workflow_name": "API", "ran_workflow_path": ".github/workflows/api.yml", "ran_start_seconds": 20.0, "ran_job_seconds": 300.0} {
		if f[k] != want {
			t.Errorf("%s = %v, want %v", k, f[k], want)
		}
	}
	got, ok := FromFields(r.Time, f)
	if !ok || !reflect.DeepEqual(got, r) {
		t.Errorf("read back\n%+v\nwant\n%+v", got, r)
	}
	// The JSON has nothing of the made-for job: an exclude list can hide it.
	if b, _ := json.Marshal(got); bytes.Contains(b, []byte("web")) {
		t.Errorf("the JSON names the other repository: %s", b)
	}
	// No swap: no new field.
	one := Job{JobID: 1, VM: "jobvm-1", Repo: "acme/web", Created: swapEnd.Add(-time.Minute), Deleted: swapEnd}
	for k := range logged(t, one.Record()) {
		if strings.HasPrefix(k, "ran_") {
			t.Errorf("a line with no swap has %s", k)
		}
	}
	// A VM that ran no job stays with the job that it was made for.
	one.Unused, one.Ran = true, &provider.CostJob{Job: "2", Repo: "acme/api"}
	if r := one.Record(); r.Job != "1" || r.MadeFor != nil {
		t.Errorf("unused VM: %+v", r)
	}
}

func TestRanOn(t *testing.T) {
	x := RanOn{}
	x.Add("vm-a", "2")
	x.Add("vm-a", "2")
	x.Add("vm-b", "3")
	x.Add("vm-b", "4")
	x.Add("vm-b", "3")
	x.Add("", "5")
	for _, c := range []struct {
		r    provider.CostRecord
		want string
	}{
		{provider.CostRecord{Job: "1", VM: "vm-a"}, "2"},
		{provider.CostRecord{Job: "1", VM: "vm-a", Unused: true}, "1"},
		{provider.CostRecord{Job: "7", VM: "vm-a", MadeFor: &provider.CostJob{Job: "1"}}, "7"},
		{provider.CostRecord{Job: "1", VM: "vm-b"}, "1"}, // two jobs name the VM
		{provider.CostRecord{Job: "1", VM: "vm-c"}, "1"},
		{provider.CostRecord{Job: "1"}, "1"},
	} {
		if got := x.Job(c.r); got != c.want {
			t.Errorf("%+v: %s, want %s", c.r, got, c.want)
		}
	}
}

// The bill names the job that the VM was made for: a comparison with it uses
// the same VMs on the two sides.
func TestSwapBilling(t *testing.T) {
	since, now := swapEnd.Add(-time.Hour), swapEnd.Add(72*time.Hour)
	rs := []provider.CostRecord{swapRecord()}
	rep, err := Build(rs, nil, ByRepo, "", since, now)
	if err != nil || len(rep.Rows) != 1 || rep.Rows[0].Key != "acme/api" || rep.BillingNote != "" {
		t.Errorf("no bill: %+v %v", rep, err)
	}
	for _, by := range []string{ByRepo, ByWorkflow} {
		rep, err = Build(rs, []provider.BillingRow{{Day: "2026-12-25", Repo: "acme/web", Workflow: "ci_web", USD: 0.09}}, by, "acme/web", since, now)
		if err != nil || len(rep.Rows) != 1 || rep.Rows[0].BillingUSD == nil || rep.Rows[0].USD != rs[0].USD {
			t.Errorf("by %s: %+v %v", by, rep.Rows, err)
		}
	}
	var b strings.Builder
	if err := rep.WriteText(&b); err != nil || strings.Count(b.String(), billingNote) != 1 || rep.BillingNote != billingNote {
		t.Errorf("no note: %v\n%s", err, b.String())
	}
	real := []provider.RealCost{{Job: "1", Repo: "acme/web", Workflow: "ci_web", Start: since, End: swapEnd, USD: 0.09, LastExport: now}}
	got, err := BuildReal(rs, real, ByJob, "acme/web", since, now, 0)
	if err != nil || len(got.Rows) != 1 || got.Rows[0].Key != "1" || got.Rows[0].Jobs != 1 || got.Rows[0].EstimateUSD != rs[0].USD {
		t.Errorf("real cost: %+v %v", got.Rows, err)
	}
}
