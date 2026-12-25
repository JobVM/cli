// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

func TestTimelineCmd(t *testing.T) {
	at := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var asked []string
	old := eventSource
	t.Cleanup(func() { eventSource = old })
	eventSource = func(_ context.Context, c common, since time.Time, event string, max int, _ ...string) ([]events.Record, error) {
		mu.Lock()
		asked = append(asked, event)
		mu.Unlock()
		switch event {
		case "job.timeline":
			var rs []events.Record
			for i := range 10 {
				rs = append(rs, events.Record{Time: at, Event: event, Reason: "complete", Details: map[string]any{
					"phases_ms": map[string]any{"vm_insert": float64(11000 + 100*i), "github_webhook": float64(3000)}}})
			}
			return rs, nil
		case "job.failure":
			return []events.Record{{Time: at, Event: event, Reason: "oom_kill"}, {Time: at, Event: event, Reason: "job"}}, nil
		}
		t.Errorf("event %q", event)
		return nil, nil
	}
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"timeline", "--project", "proj-p1", "--name", "ci", "--since", "24h"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	slices.Sort(asked) // the two reads run at the same time
	if strings.Join(asked, ",") != "job.failure,job.timeline" {
		t.Errorf("reads %v", asked)
	}
	s := out.String()
	for _, want := range []string{"10 jobs (10 with all phases)", "github_webhook  10    3.0", "vm_insert       10    11.4        11.9",
		"Infrastructure failure rate: 10.00 % (1 of 10 jobs)", "Of these failures, 1 are out of memory or a full disk", "oom_kill  VM size  1", "job       job      1"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	out.Reset()
	if code, err := run(context.Background(), []string{"timeline", "--project", "proj-p1", "--json"}, &out); err != nil || code != 0 {
		t.Fatalf("json: %d %v", code, err)
	}
	var rep timelineReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || rep.Jobs != 10 || len(rep.Phases) != 2 || rep.InfraFailures != 1 {
		t.Errorf("json %+v %v", rep, err)
	}
	if !strings.Contains(out.String(), `"infra_failure_rate": 0.1`) {
		t.Errorf("json lacks the rate:\n%s", out.String())
	}
}
