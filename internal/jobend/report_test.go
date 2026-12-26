// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/events"
)

// The report names the jobs with a cut step list, the newest first, and
// the count of the missing steps when the event has it.
func TestSummarizeStepsCutJobs(t *testing.T) {
	var rs []events.Record
	for i := range MaxStepsCutList + 2 {
		h := map[string]any{"v": 1.0, "steps_cut": true, "steps": []any{map[string]any{"step": "a"}}}
		if i == 0 {
			h["steps_dropped"] = 42.0
		}
		rs = append(rs, events.Record{Event: string(events.JobTimeline), JobID: strconv.Itoa(100 + i), Details: map[string]any{"health": h}})
	}
	rep := Summarize(rs)
	if rep.StepsCutJobs != MaxStepsCutList+2 || len(rep.StepsCut) != MaxStepsCutList ||
		rep.StepsCut[0] != (StepsCutJob{JobID: "100", StepsDropped: 42}) || rep.StepsCut[1] != (StepsCutJob{JobID: "101"}) {
		t.Errorf("%d %+v", rep.StepsCutJobs, rep.StepsCut)
	}
}

// TestReportDetails: Summarize needs only the details that ReportDetails names.
func TestReportDetails(t *testing.T) {
	var all map[string]any
	if err := json.Unmarshal([]byte(`{"phases_ms":{"queue_task":90000,"job":5000},"wait_ms_by_reason":{"max_vms":80000},"cpu_model":"x",
		"health":{"v":1,"psi":true,"job":{"n":9,"psi":{"cpu_some":[10,20]},"disk":{"await_p95_ms":4,"ops":2},"dns":{"n":4,"fail":1,"p95_ms":3},
		"tcp":{"n":5,"fail":1,"segs":100,"retrans":2,"connect_p95_ms":7}},"steps":[{"step":"a"}],"groups":[{"host":"h"}],"steps_cut":true,"steps_dropped":3,"tools":[{"name":"go"}]}}`), &all); err != nil {
		t.Fatal(err)
	}
	some := map[string]any{}
	for _, k := range ReportDetails {
		k, field, part := strings.Cut(k, ".")
		if !part {
			some[k] = all[k]
			continue
		}
		o, _ := some[k].(map[string]any)
		if o == nil {
			o = map[string]any{}
			some[k] = o
		}
		o[field] = all[k].(map[string]any)[field]
	}
	rec := func(d map[string]any) []events.Record {
		return []events.Record{{Event: string(events.JobTimeline), Reason: string(events.Complete), JobID: "7", Details: d}}
	}
	want, got := Summarize(rec(all)), Summarize(rec(some))
	if want.StepsCutJobs != 1 || want.StepsCut[0].StepsDropped != 3 || len(want.Health) < 6 || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}
