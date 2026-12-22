// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// liveVM is an API with the running VM NAME-99 of the job 99.
func liveVM(name string, serial any) *fakeAPI {
	f := newFakeAPI()
	vm := name + "-99"
	f.get[computeAPI+"projects/test-proj/aggregated/instances"] = map[string]any{"items": map[string]any{"zones/us-central1-a": map[string]any{
		"instances": []any{map[string]any{"name": vm, "zone": "zones/us-central1-a", "status": "RUNNING"}}}}}
	f.get[computeAPI+"projects/test-proj/zones/us-central1-a/instances/"+vm+"/serialPort"] = serial
	return f
}

func jobEvent(event, reason, job, runner string, details map[string]any) map[string]any {
	return logLine("2026-12-22T09:55:00Z", "2026-12-22T09:55:01Z", map[string]any{"message": "event " + event, "jobvm_event": 1,
		"event": event, "reason": reason, "job_id": job, "runner": runner, "details": details})
}

func logsOf(t *testing.T, f *fakeAPI, name, arg string) string {
	t.Helper()
	var out bytes.Buffer
	if err := printLogs(t.Context(), f, common{project: "test-proj", region: "us-central1", name: name}, arg, false, time.Hour, &out, time.Now()); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

const startedFilter = `jsonPayload.event="runner.started" AND jsonPayload.runner=`

// After a swap, the VM of a waiting job runs another job. Its console is
// not the log of the waiting job: the reason of the wait is the answer.
func TestLogsAfterSwap(t *testing.T) {
	console := map[string]any{"contents": "jobvm-agent: console of the other job\n"}
	capWait := jobEvent("launch.skip", "cap_wait", "99", "", map[string]any{"cap": "max_vms"})
	const reason = "the install is at its limit max_vms"

	f := liveVM("swap-a", console)
	f.logs["jsonPayload.job=99"] = []map[string]any{capWait}
	f.logs[startedFilter] = []map[string]any{jobEvent("runner.started", "vm", "77", "swap-a-99", nil)}
	s := logsOf(t, f, "swap-a", "99")
	if !strings.Contains(s, reason) || !strings.Contains(s, "next step: ") || !strings.Contains(s, "swap-a-99 ran the job 77") || strings.Contains(s, "console of the other job") {
		t.Errorf("the waiting job:\n%s", s)
	}
	// A VM name asks for the console of the VM.
	if s := logsOf(t, f, "swap-a", "swap-a-99"); !strings.Contains(s, "console of the other job") {
		t.Errorf("the VM name:\n%s", s)
	}

	// The VM is gone: its lines in Cloud Logging are of the other job.
	f.get[computeAPI+"projects/test-proj/aggregated/instances"] = map[string]any{"items": map[string]any{}}
	f.logs[`labels.instance_name="swap-a-99"`] = []map[string]any{{"timestamp": "2026-12-22T09:55:00Z", "textPayload": "jobvm-agent: console of the other job"}}
	if s := logsOf(t, f, "swap-a", "99"); !strings.Contains(s, reason) || strings.Contains(s, "console of the other job") {
		t.Errorf("the VM is gone:\n%s", s)
	}

	// The job itself started on another VM.
	f.logs["jsonPayload.job=99"] = []map[string]any{jobEvent("runner.started", "vm", "99", "swap-a-55", nil), capWait}
	if s := logsOf(t, f, "swap-a", "99"); !strings.Contains(s, "the job 99 started on swap-a-55") || strings.Contains(s, "reason: ") || strings.Contains(s, reason) {
		t.Errorf("the job started:\n%s", s)
	}

	// The VM runs its own job: the console, and no reason.
	f = liveVM("swap-b", console)
	own := jobEvent("runner.started", "vm", "99", "swap-b-99", nil)
	f.logs["jsonPayload.job=99"], f.logs[startedFilter] = []map[string]any{own}, []map[string]any{own}
	if s := logsOf(t, f, "swap-b", "99"); !strings.Contains(s, "serial console, 1 lines") || strings.Contains(s, "next step") {
		t.Errorf("the own job:\n%s", s)
	}

	// No start event yet: the console, and the reason too.
	f = liveVM("swap-c", console)
	f.logs["jsonPayload.job=99"] = []map[string]any{capWait}
	if s := logsOf(t, f, "swap-c", "99"); !strings.Contains(s, "serial console, 1 lines") || !strings.Contains(s, reason) {
		t.Errorf("no start event:\n%s", s)
	}
}

// Google Cloud refuses the console of a VM that it still makes.
func TestLogsVMNotReady(t *testing.T) {
	f := liveVM("new-a", &gcpdoctor.HTTPError{Code: 400, Msg: "The resource 'projects/test-proj/zones/us-central1-a/instances/new-a-99' is not ready"})
	for _, arg := range []string{"99", "new-a-99"} {
		if s := logsOf(t, f, "new-a", arg); !strings.Contains(s, "Google Cloud still makes this VM") || strings.Contains(s, "HTTP 400") {
			t.Errorf("%s:\n%s", arg, s)
		}
	}
	f = liveVM("new-b", &gcpdoctor.HTTPError{Code: 400, Msg: "Invalid value"})
	var out bytes.Buffer
	if err := printLogs(t.Context(), f, common{project: "test-proj", region: "us-central1", name: "new-b"}, "99", false, time.Hour, &out, time.Now()); err == nil {
		t.Error("another HTTP 400 gives no error")
	}
}
