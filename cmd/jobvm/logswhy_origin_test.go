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

// "jobvm logs" reads the earlier origin values: a false line from before a
// renewal is not the reason of the job.
func TestPrintWhyOriginRenewed(t *testing.T) {
	rev := func(created, token, since string) map[string]any {
		return map[string]any{"createTime": created, "containers": []any{map[string]any{"env": []any{
			map[string]any{"name": "JOBVM_EVENT_ORIGIN_TOKEN", "value": token},
			map[string]any{"name": "JOBVM_EVENT_ORIGIN_SINCE", "value": since}}}}}
	}
	r1 := rev("2026-12-22T01:00:00Z", "v1", "2026-12-22T02:00:00Z")
	r2 := rev("2026-12-22T09:00:00Z", "v2", "2026-12-22T10:00:00Z")
	c := common{project: "p", region: "r", name: onceName("why-renewed")}
	api := newFakeAPI()
	svc := "https://run.googleapis.com/v2/projects/p/locations/r/services/" + c.name + "-controller"
	api.get[svc] = map[string]any{"template": r2}
	api.get[svc+"/revisions"] = map[string]any{"revisions": []any{r2, r1}}
	at := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	false1 := gcpdoctor.LogEntry{Timestamp: at, ReceiveTime: at, JSONPayload: map[string]any{"jobvm_event": 1.0,
		"event": "launch.fail", "reason": "error", "job_id": "8", "details": map[string]any{"missing_permission": "evil"}}}
	var out bytes.Buffer
	printWhy(t.Context(), api, c, whyInput{arg: "8", ctl: []gcpdoctor.LogEntry{false1}}, &out)
	if out.Len() != 0 {
		t.Errorf("a false line gives a reason: %s", out.String())
	}
	if !strings.Contains(strings.Join(api.calls, "\n"), "/revisions") {
		t.Errorf("no read of the earlier values: %v", api.calls)
	}
}
