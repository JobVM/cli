// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// timelineEvent is the log line that the emitter writes for a
// job.timeline event with the quota texts in each field that the caller
// can fill.
func timelineEvent(t *testing.T) map[string]any {
	t.Helper()
	const bad = `QUOTA_EXCEEDED ZONE_RESOURCE_POOL_EXHAUSTED ` + regionWaitText
	var buf bytes.Buffer
	em := &events.Emitter{Log: slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{ReplaceAttr: func(g []string, a slog.Attr) slog.Attr {
		if len(g) == 0 && a.Key == slog.MessageKey {
			a.Key = "message" // as the log handler of the controller
		}
		return a
	}}))}
	em.Emit(context.Background(), events.Event{Name: events.JobTimeline, Reason: events.Complete, Repo: bad, Workflow: bad, JobName: bad,
		Runner: bad, VM: bad, Zone: bad, Details: map[string]any{"err": bad, "message": bad}})
	var f map[string]any
	if err := json.Unmarshal(buf.Bytes(), &f); err != nil || f["event"] != "job.timeline" {
		t.Fatalf("event line: %v, event %v", err, f["event"])
	}
	return f
}

// The filter of QuotaEvents leaves out the request lines and the
// job.timeline events. This test proves that such a line is never a
// quota event: QuotaEvents counts none of them when it gets them.
func TestQuotaEventsLeavesOutNoEvent(t *testing.T) {
	line := func(more map[string]any) map[string]any {
		m := map[string]any{"timestamp": ts(time.Minute), "severity": "WARNING"}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	left := []any{
		line(map[string]any{"jsonPayload": timelineEvent(t)}),
		line(map[string]any{"httpRequest": map[string]any{"status": 404, "requestUrl": "https://x.example/QUOTA_EXCEEDED"}}),
		line(map[string]any{"httpRequest": map[string]any{"status": 404, "requestUrl": "https://x.example/ZONE_RESOURCE_POOL_EXHAUSTED"}}),
	}
	counted := []any{
		line(map[string]any{"jsonPayload": map[string]any{"message": "launch failed", "err": `Quota 'N2D_CPUS' exceeded. Limit: 24.0 in region us-central1. QUOTA_EXCEEDED`}}),
		line(map[string]any{"jsonPayload": map[string]any{"message": "event job.requeue QUOTA_EXCEEDED", "event": "job.requeue"}}),
		line(map[string]any{"textPayload": "ZONE_RESOURCE_POOL_EXHAUSTED"}),
		line(map[string]any{"jsonPayload": map[string]any{"message": regionWaitText, "quota": "N2D_CPUS"}}),
	}
	for name, c := range map[string]struct {
		lines []any
		want  int
	}{"left out": {left, 0}, "counted": {counted, 4}} {
		f := newFake()
		f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": c.lines})
		es, err := QuotaEvents(t.Context(), f, "p1", "jobvm-controller", now.Add(-time.Hour))
		n := 0
		for _, e := range es {
			n += e.Count
		}
		if err != nil || n != c.want {
			t.Errorf("%s: %d events, want %d: %+v %v", name, n, c.want, es, err)
		}
	}
}

func TestQuotaEventsFilter(t *testing.T) {
	p := &pagedLogs{}
	if _, err := QuotaEvents(t.Context(), p, "p1", "jobvm-controller", now); err != nil || len(p.filters) != 1 {
		t.Fatalf("%d reads: %v", len(p.filters), err)
	}
	for _, w := range []string{`("QUOTA_EXCEEDED" OR "ZONE_RESOURCE_POOL_EXHAUSTED" OR "` + regionWaitText + `")`,
		` AND NOT logName="projects/p1/logs/run.googleapis.com%2Frequests"`, ` AND NOT jsonPayload.event="job.timeline"`} {
		if !strings.Contains(p.filters[0], w) {
			t.Errorf("the filter has no %s: %s", w, p.filters[0])
		}
	}
}

// A read that stops at its limit gives the least count.
func TestQuotaEventsAtLeast(t *testing.T) {
	for n, want := range map[int]string{maxQuotaLines - 1: "1999x ZONE", maxQuotaLines: "at least 2000x ZONE"} {
		lines := make([]any, n)
		for i := range lines {
			lines[i] = map[string]any{"timestamp": ts(time.Minute), "insertId": fmt.Sprint(i), "textPayload": "ZONE_RESOURCE_POOL_EXHAUSTED"}
		}
		f := newFake()
		f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": lines})
		es, err := QuotaEvents(t.Context(), f, "p1", "jobvm-controller", now.Add(-time.Hour))
		if err != nil || len(es) != 1 || !strings.HasPrefix(es[0].Text(now), want) {
			t.Errorf("%d lines: %+v %v", n, es, err)
		}
	}
}
