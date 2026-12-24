// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// After a swap, "jobvm logs JOB" reads the VM that ran the job.
func TestLogsReadTheVMOfTheJob(t *testing.T) {
	f := liveVM("end-a", map[string]any{"contents": "jobvm-agent: console of the other job\n"})
	f.logs["jsonPayload.job=99"] = []map[string]any{jobEvent("runner.started", "vm", "99", "end-a-55", nil)}
	f.logs[startedFilter] = []map[string]any{jobEvent("runner.started", "vm", "77", "end-a-99", nil)}
	f.logs[`labels.instance_name="end-a-55"`] = []map[string]any{{"timestamp": "2026-12-22T09:55:00Z", "textPayload": "jobvm-agent: the log of the job 99"}}
	s := logsOf(t, f, "end-a", "99")
	if !strings.HasPrefix(s, "the job 99 started on end-a-55, the VM of the job 55") || !strings.Contains(s, "the log of the job 99") {
		t.Errorf("not the VM of the job:\n%s", s)
	}
	for _, w := range []string{"other job", "job 77", "jobvm logs end-a-99", "To see its log"} {
		if strings.Contains(s, w) {
			t.Errorf("%q in:\n%s", w, s)
		}
	}
	// A new try of the same job is no swap.
	f.logs["jsonPayload.job=99"] = []map[string]any{jobEvent("runner.started", "vm", "99", "end-a-99-a2", nil)}
	if s := logsOf(t, f, "end-a", "99"); !strings.HasPrefix(s, "the job 99 started on end-a-99-a2, a later VM of the job\n") {
		t.Errorf("a new try:\n%s", s)
	}
	// A waiting job: no command for the log of another job.
	f.logs["jsonPayload.job=99"] = nil
	if s := logsOf(t, f, "end-a", "99"); !strings.Contains(s, "end-a-99 ran the job 77, not the job 99") || strings.Contains(s, "jobvm logs end-a-99") {
		t.Errorf("a waiting job:\n%s", s)
	}
}

func endEvent(event, reason string, details map[string]any) map[string]any {
	e := jobEvent(event, reason, "99", "end-b-99", details)
	p := e["jsonPayload"].(map[string]any)
	p["repo"], p["run_id"] = "acme/app", "7"
	return e
}

// The log of a failed job ends with the reason and the page of the job.
func TestLogsFailedJob(t *testing.T) {
	t.Setenv("JOBVM_GITHUB_HOST", "")
	for _, c := range []struct{ class, want string }{
		{"job", "a step of the job failed. The cause is in the job, not in JobVM"},
		{"preempted", "took the spot VM back"},
		{"disk_full", "no free disk space"},
		{"cancelled", "was cancelled"},
	} {
		f := liveVM("end-b", map[string]any{"contents": "jobvm-agent: x\n"})
		f.logs["jsonPayload.job=99"] = []map[string]any{endEvent("job.failure", c.class, map[string]any{"conclusion": "failure"}), jobEvent("runner.started", "vm", "99", "end-b-99", nil)}
		s := logsOf(t, f, "end-b", "99")
		for _, w := range []string{c.want, "next step: ", "step output: only on GitHub: https://github.com/acme/app/actions/runs/7/job/99"} {
			if !strings.Contains(s, w) {
				t.Errorf("%s: no %q in:\n%s", c.class, w, s)
			}
		}
		// The VM is gone: the line of the event has its reason too.
		f.get[computeAPI+"projects/test-proj/aggregated/instances"] = map[string]any{"items": map[string]any{}}
		if s := logsOf(t, f, "end-b", "99"); !strings.Contains(s, "event job.failure: "+c.class) || !strings.Contains(s, c.want) {
			t.Errorf("%s: the controller line:\n%s", c.class, s)
		}
	}
	// A repository name that is no name gives no link.
	f := liveVM("end-b", map[string]any{"contents": "jobvm-agent: x\n"})
	e := endEvent("job.failure", "job", nil)
	e["jsonPayload"].(map[string]any)["repo"] = "acme/app\x1b[2J evil"
	f.logs["jsonPayload.job=99"] = []map[string]any{e}
	if s := logsOf(t, f, "end-b", "99"); strings.Contains(s, "evil") || !strings.Contains(s, "step output: only on GitHub, on the page of the job") {
		t.Errorf("a bad name: %q", s)
	}
}

// The start phases of the job, the slowest first.
func TestLogsStartPhases(t *testing.T) {
	f := liveVM("end-b", map[string]any{"contents": "jobvm-agent: x\n"})
	f.logs["jsonPayload.job=99"] = []map[string]any{endEvent("job.timeline", "complete", map[string]any{"conclusion": "success", "phases_ms": map[string]any{
		"github_webhook": 800.0, "queue_task": 500.0, "vm_insert": 51785.0, "vm_provision": 4000.0, "guest_boot": 4200.0, "runner_register": 5000.0, "github_assign": 700.0, "job": 90000.0, "vm_delete": 9000.0}})}
	s := logsOf(t, f, "end-b", "99")
	i, j := strings.Index(s, "vm_insert"), strings.Index(s, "runner_register")
	if !strings.Contains(s, "start of the job: 67.0 s") || i < 0 || j < i || !strings.Contains(s, "<- slowest") || !strings.Contains(s, "why: Google Cloud needed 51.8 s to make the VM") || strings.Contains(s, "vm_delete") {
		t.Errorf("the phases:\n%s", s)
	}
}
