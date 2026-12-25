// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

func TestRightsizeCmd(t *testing.T) {
	at := time.Now().Add(-13*24*time.Hour - 12*time.Hour)
	old, oldP := eventSource, rightsizePrices
	t.Cleanup(func() { eventSource, rightsizePrices = old, oldP })
	rightsizePrices = func(region, mt string) (float64, float64) {
		switch mt {
		case "n2d-standard-8":
			return 0.40, 0.08
		case "n2d-standard-4":
			return 0.20, 0.04
		case "n2d-standard-2":
			return 0.10, 0.02
		}
		return 0, 0
	}
	eventSource = func(_ context.Context, c common, since time.Time, event string, max int, _ ...string) ([]events.Record, error) {
		if event == "job.failure" { // an OOM kill keeps the memory
			return nil, nil
		}
		if event != "job.usage" {
			t.Errorf("event %q", event)
		}
		var rs []events.Record
		for i := range 14 { // one hour each on n2d-standard-8, spot; 1.6 vCPUs, 6 GB
			rs = append(rs, events.Record{Time: at.Add(time.Duration(i) * 6 * time.Hour), Event: event, Reason: "sampled", Repo: "acme/web", Workflow: "ci",
				JobName: "build", Machine: "n2d-standard-8", Zone: "us-central1-a", Spot: "true",
				Details: map[string]any{"vcpus": float64(8), "mem_total_mb": float64(32768), "cpu_p95_pm": float64(200),
					"mem_max_mb": float64(6144), "job_ms": float64(3_600_000), "req_cpu": float64(8)}})
		}
		rs = append(rs, events.Record{Time: at, Event: event, Reason: "sampled", Repo: "acme/web", Workflow: "ci",
			JobName: "test", Machine: "n2d-standard-2", Zone: "us-central1-a", Spot: "true",
			Details: map[string]any{"vcpus": float64(2), "mem_total_mb": float64(8192), "cpu_p95_pm": float64(990),
				"mem_max_mb": float64(2000), "job_ms": float64(600_000)}})
		return rs, nil
	}
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"rightsize", "--project", "proj-p1", "--since", "14d"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	s := out.String()
	// 14 h in 14 days -> 30 h per 30 days; spot 0.08 -> 0.04 USD/h saves 1.20.
	for _, want := range []string{"15 sampled jobs in 2 groups", "cpu=8 → cpu=4", "1.6 of 8 (20 %)", "1.20",
		"about 1.20 USD per 30 days", "6.0 GB", "14 jobs on ", "Not enough data yet: 1 group.", "JobVM changes no shape"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "acme/web  ci        test") {
		t.Errorf("a group without a suggestion is printed without --all:\n%s", s)
	}
	out.Reset()
	if code, err := run(context.Background(), []string{"rightsize", "--project", "proj-p1", "--all", "--json"}, &out); err != nil || code != 0 {
		t.Fatalf("json: %d %v", code, err)
	}
	var rep rightsizeReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || rep.Jobs != 15 || len(rep.Suggestions) != 2 || rep.SaveUSDMonth != 1.2 {
		t.Fatalf("json %+v %v", rep, err)
	}
	if rep.Suggestions[1].JobName != "test" || !rep.Suggestions[1].NotEnough {
		t.Errorf("second group %+v", rep.Suggestions[1])
	}
}
