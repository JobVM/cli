// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

func TestCacheReportCmd(t *testing.T) {
	at := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	old := eventSource
	t.Cleanup(func() { eventSource = old })
	var asked []string
	eventSource = func(_ context.Context, c common, since time.Time, event string, max int) ([]events.Record, error) {
		asked = append(asked, event)
		if d := time.Since(since); d < 6*24*time.Hour || d > 8*24*time.Hour {
			t.Errorf("since %v", since)
		}
		var rs []events.Record
		for i := range 4 {
			vm := fmt.Sprintf("jobvm-%d", i)
			key := fmt.Sprintf("deps-%040x", i)
			switch event {
			case "cache.op":
				rs = append(rs,
					events.Record{Time: at, Event: event, Reason: "restore_miss", Repo: "acme/web", VM: vm, Details: map[string]any{"key": key, "version": "v1", "restore_keys": 0.0}},
					events.Record{Time: at, Event: event, Reason: "save", Repo: "acme/web", VM: vm, Details: map[string]any{"key": key, "version": "v1", "size": float64(i + 1)}},
					events.Record{Time: at, Event: event, Reason: "uploaded", Repo: "acme/web", VM: vm, Details: map[string]any{"key": key, "version": "v1", "bytes": float64(i + 1), "ms": 6000.0}})
			case "job.timeline":
				rs = append(rs, events.Record{Time: at, Event: event, Reason: "complete", Repo: "acme/web", VM: vm, Workflow: "ci", JobName: "build",
					Details: map[string]any{"phases_ms": map[string]any{"job": 300000.0}}})
			}
		}
		return rs, nil
	}
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"cache", "report", "--project", "proj-p1", "--since", "7d"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	s := out.String()
	for _, want := range []string{"acme/web", "deps-*", "key_churn", "hashFiles", "4 saves", "no_data"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	if strings.Join(asked, ",") != "cache.op,job.timeline" {
		t.Errorf("events read %v", asked)
	}
	out.Reset()
	if code, err := run(context.Background(), []string{"cache", "report", "--project", "proj-p1", "--json"}, &out); err != nil || code != 0 {
		t.Fatalf("json: %d %v", code, err)
	}
	var rep cacheReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || len(rep.Groups) != 1 || rep.Groups[0].Saves != 4 || len(rep.Findings) == 0 {
		t.Fatalf("json %+v %v", rep, err)
	}
	if code, _ := run(context.Background(), []string{"cache", "nope"}, &out); code != 2 {
		t.Errorf("unknown subcommand: code %d", code)
	}
}
