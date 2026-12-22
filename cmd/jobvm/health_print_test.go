// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/jobend"
	"github.com/jobvm/cli/internal/rightsize"
)

func TestPrintTimelineHealth(t *testing.T) {
	var out bytes.Buffer
	rep := timelineReport{Install: "ci", Since: time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC),
		Report: jobend.Report{Jobs: 4, Complete: 4, HealthJobs: 3, StepsCutJobs: 4,
			StepsCut: []jobend.StepsCutJob{{JobID: "501", StepsDropped: 42}, {JobID: "502"}},
			Health:   []jobend.HealthStat{{Key: "psi_mem_full_p95", N: 3, P50: 1.5, P95: 7}, {Key: "dns_p95_ms", N: 3, P50: 20, P95: 150}}}}
	printTimeline(&out, rep)
	s := out.String()
	for _, want := range []string{"Pressure and network health (eBPF plugin): 3 of 4 jobs", "psi_mem_full_p95", "1.5", "dns_p95_ms", "150.0",
		"The report of 4 jobs does not have all steps", "The jobs: 501 (42 steps missing), 502, and 2 more"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}

func TestPrintRightsizeFindings(t *testing.T) {
	var out bytes.Buffer
	rep := rightsizeReport{Install: "ci", Report: rightsize.Report{Jobs: 10, Groups: 1, HealthJobs: 10,
		Suggestions: []rightsize.Suggestion{{Repo: "acme/web", Workflow: "ci", JobName: "build", Jobs: 10, VCPUs: 8,
			MachineType: "n2d-standard-8", Notes: []string{"pressure"},
			Findings: []rightsize.Finding{{Code: rightsize.FindMemoryPressure, Key: "psi_mem_full_p95", Value: 8, Limit: 5, Unit: "%",
				Advice: "Use more memory."}}}}}}
	printRightsize(&out, rep, false)
	s := out.String()
	for _, want := range []string{"Findings", "acme/web ci build (8 vCPUs)", "memory_pressure", "psi_mem_full_p95 p95 8.0 % (limit 5 %)", "Use more memory."} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
}
