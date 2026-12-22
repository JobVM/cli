// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// pagedLogs serves n log lines of job.timeline in pages of the asked
// size, and records the page sizes and filters.
type pagedLogs struct {
	n       int
	sizes   []int
	filters []string
}

func (p *pagedLogs) Get(context.Context, string, any) error { return errors.New("no GET") }

func (p *pagedLogs) Post(_ context.Context, url string, in, out any) error {
	body := in.(map[string]any)
	size := body["pageSize"].(int)
	p.sizes = append(p.sizes, size)
	p.filters = append(p.filters, body["filter"].(string))
	from := 0
	if tok, ok := body["pageToken"].(string); ok {
		fmt.Sscan(tok, &from)
	}
	var es []map[string]any
	for i := from; i < min(from+size, p.n); i++ {
		es = append(es, map[string]any{"timestamp": ts(0), "jsonPayload": map[string]any{"jobvm_event": 1, "event": "job.timeline",
			"job_id": fmt.Sprint(i), "details": map[string]any{"phases_ms": map[string]any{"job": 1000}}}})
	}
	ans := map[string]any{"entries": es}
	if from+size < p.n {
		ans["nextPageToken"] = fmt.Sprint(from + size)
	}
	b, _ := json.Marshal(ans)
	return json.Unmarshal(b, out)
}

func TestReadEventsEach(t *testing.T) {
	p := &pagedLogs{n: 1200}
	var ids []string
	err := ReadEventsEach(context.Background(), p, Origin{}, proj, "jobvm", now, time.Time{}, "job.timeline", 1100, 500, func(r events.Record) error {
		ids = append(ids, r.JobID)
		return nil
	})
	if err != nil || len(ids) != 1100 || ids[0] != "0" || ids[1099] != "1099" {
		t.Fatalf("read %d lines: %v", len(ids), err)
	}
	if fmt.Sprint(p.sizes) != "[500 500 100]" {
		t.Errorf("page sizes %v", p.sizes)
	}
	// An error of fn stops the read.
	p = &pagedLogs{n: 1200}
	stop := errors.New("stop")
	err = ReadEventsEach(context.Background(), p, Origin{}, proj, "jobvm", now, time.Time{}, "job.timeline", 5000, 2000, func(events.Record) error { return stop })
	if !errors.Is(err, stop) || fmt.Sprint(p.sizes) != "[1000]" {
		t.Errorf("stop: %v, page sizes %v", err, p.sizes)
	}
	// ReadLogs keeps its result: all lines, pages of 1000.
	p = &pagedLogs{n: 1200}
	es, err := ReadLogs(context.Background(), p, proj, "f", 5000)
	if err != nil || len(es) != 1200 || fmt.Sprint(p.sizes) != "[1000 1000]" {
		t.Errorf("ReadLogs: %d %v %v", len(es), err, p.sizes)
	}
}

func TestReadJobEvents(t *testing.T) {
	p := &pagedLogs{n: 3}
	rs, err := ReadJobEvents(context.Background(), p, Origin{}, proj, "jobvm", now, "4242", 200)
	if err != nil || len(rs) != 3 {
		t.Fatalf("%d %v", len(rs), err)
	}
	if f := p.filters[0]; !strings.Contains(f, `jsonPayload.job_id="4242"`) || !strings.Contains(f, `jsonPayload.install="jobvm"`) {
		t.Errorf("filter %s", f)
	}
}
