// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"strconv"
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
