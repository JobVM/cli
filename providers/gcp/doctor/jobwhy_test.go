// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// JobWhys reads the lines of all jobs with one call.
func TestJobWhys(t *testing.T) {
	f := newFake()
	line := func(fields map[string]any) map[string]any {
		return map[string]any{"timestamp": now.Format(time.RFC3339), "jsonPayload": fields}
	}
	f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": []any{
		line(map[string]any{"message": "event launch.skip", "jobvm_event": 1, "event": "launch.skip", "reason": "cap_wait", "job_id": "8", "details": map[string]any{"cap": "max_vms"}}),
		line(map[string]any{"message": "task: wait, will retry", "job": 9, "err": "old instance is STOPPING"}),
		line(map[string]any{"message": "webhook: job refused", "job": 7, "reason": "not asked for"}),
	}})
	got, err := JobWhys(context.Background(), f, Origin{}, "p", "ci-two", now.Add(-time.Hour), []int64{8, 9, 10})
	if err != nil || len(got) != 2 || got[8].Code != "cap_wait" || !strings.Contains(got[9].Reason, "old instance is STOPPING") {
		t.Errorf("%v %+v", err, got)
	}
	if len(f.calls) != 1 {
		t.Errorf("calls %v", f.calls)
	}
	if got, err := JobWhys(context.Background(), f, Origin{}, "p", "ci-two", now, nil); err != nil || got != nil || len(f.calls) != 1 {
		t.Errorf("no job: %v %v", got, err)
	}
}

type filterAPI struct {
	API
	filter string
}

func (f *filterAPI) Post(ctx context.Context, url string, in, out any) error {
	f.filter, _ = in.(map[string]any)["filter"].(string)
	return f.API.Post(ctx, url, in, out)
}

// The lines of another install in the project give no reason.
func TestJobWhysOneInstall(t *testing.T) {
	f := newFake()
	f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": []any{}})
	a := &filterAPI{API: f}
	if _, err := JobWhys(context.Background(), a, Origin{}, "p", "ci-two", now, []int64{8}); err != nil {
		t.Fatal(err)
	}
	if want := `resource.labels.service_name=("ci-two-controller" OR "ci-two-tasks" OR "ci-two-console" OR "ci-two-listener")`; !strings.Contains(a.filter, want) {
		t.Errorf("filter %s", a.filter)
	}
}

// A false line from before a renewal of the origin value must not become
// the reason of a job. A line with a value of the controller gives a
// checked reason. A line from before the first value can be of an older
// controller or of a VM: it gives a reason that is not checked.
func TestJobWhysOriginRenewed(t *testing.T) {
	const v1, v2 = "value1", "value2"
	f := newFake()
	f.set("GET", revisionsURL, map[string]any{"revisions": []any{
		testRevision("2026-12-22T09:00:00Z", v2, "2026-12-22T10:00:00Z"),
		testRevision("2026-12-22T01:00:00Z", v1, "2026-12-22T02:00:00Z"),
		testRevision("2026-12-20T00:00:00Z", "", "")}})
	o, err := InsideFacts(originEnv(v2, "2026-12-22T10:00:00Z"), nil).Origin(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	line := func(job, origin, received string) map[string]any {
		p := map[string]any{"jobvm_event": 1, "event": "launch.fail", "reason": "error", "job_id": job,
			"details": map[string]any{"missing_permission": "actions", "fix": "run this command"}}
		if origin != "" {
			p[events.OriginField] = origin
		}
		return map[string]any{"insertId": job, "timestamp": received, "receiveTimestamp": received, "jsonPayload": p}
	}
	f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": []any{
		line("1", v2, "2026-12-22T11:00:00Z"),
		line("2", v1, "2026-12-22T08:00:00Z"),
		line("3", "", "2026-12-22T08:00:00Z"),
		line("4", "guess", "2026-12-22T08:00:00Z"),
		line("5", v1, "2026-12-22T11:00:00Z"),
		line("6", "", "2026-12-21T08:00:00Z"),
	}})
	got, err := JobWhys(t.Context(), f, o, "p", "jobvm", now, []int64{1, 2, 3, 4, 5, 6})
	if err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 2; id++ {
		if w := got[id]; w.Unchecked || w.Next != "run this command" {
			t.Errorf("job %d, a line of the controller: %+v", id, w)
		}
	}
	for id := int64(3); id <= 5; id++ {
		if w, ok := got[id]; ok {
			t.Errorf("job %d: a false line gives a reason: %+v", id, w)
		}
	}
	if w := got[6]; !w.Unchecked || w.Code == "" || w.Next == "run this command" {
		t.Errorf("a line from before the first value: %+v", w)
	}
}
