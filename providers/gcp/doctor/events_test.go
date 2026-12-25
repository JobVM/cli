// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

// pagedLogs serves n log lines of job.timeline in pages of the asked
// size, and records the page sizes and filters. As Cloud Logging does,
// each page after the first one starts with the last line of the page
// before. All lines have the same time.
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
		es = append(es, map[string]any{"timestamp": ts(0), "logName": "l", "insertId": fmt.Sprint("i", i), "jsonPayload": map[string]any{"jobvm_event": 1, "event": "job.timeline",
			"job_id": fmt.Sprint(i), "details": map[string]any{"phases_ms": map[string]any{"job": 1000}}}})
	}
	ans := map[string]any{"entries": es}
	if from+size < p.n {
		ans["nextPageToken"] = fmt.Sprint(from + size - 1)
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
	for i, id := range ids {
		if id != fmt.Sprint(i) {
			t.Fatalf("line %d is %s: a line counts two times or is lost", i, id)
		}
	}
	// A later page asks for one line more: its first line is a repeat.
	if fmt.Sprint(p.sizes) != "[500 501 101]" {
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

// TestReadLogsRepeat: Cloud Logging gives the last line of a page again
// as the first line of the next page. The line counts one time, also with
// small pages and at the limit. Lines with the same content and different
// insert IDs are different lines.
func TestReadLogsRepeat(t *testing.T) {
	for _, c := range []struct{ n, limit, page, want int }{
		{10, 100, 3, 10}, {10, 100, 2, 10}, {4, 100, 1, 4}, {10, 7, 3, 7}, {10, 1, 3, 1}, {10, 4, 3, 4}, {10, 10, 5, 10},
	} {
		p := &pagedLogs{n: c.n}
		got := 0
		err := ReadLogsEach(t.Context(), p, proj, "f", c.limit, c.page, func(es []LogEntry) error {
			for _, e := range es {
				if id := e.JSONPayload["job_id"]; id != fmt.Sprint(got) {
					t.Errorf("%+v: line %d is %v", c, got, id)
				}
				got++
			}
			return nil
		})
		if err != nil || got != c.want {
			t.Errorf("%+v: %d lines, %v", c, got, err)
		}
	}
}

// TestCostLinesRepeat: the cost total has each line one time.
func TestCostLinesRepeat(t *testing.T) {
	p := &pagedLogs{n: 2500}
	es, err := ReadLogs(t.Context(), p, proj, CostFilter(provider.CostQuery{Name: "jobvm", Since: now}), MaxCostLines)
	if err != nil || len(es) != 2500 {
		t.Errorf("%d cost lines, want 2500: %v", len(es), err)
	}
}

// jobLogs has the lines of one job, and answers with the ones in the period
// of the filter.
type jobLogs struct {
	mu      sync.Mutex
	lines   map[time.Duration]string // age: reason
	filters []string
	bad     time.Duration // an error for the part with this age; it never waits
}

func (l *jobLogs) Get(context.Context, string, any) error { return errors.New("no GET") }

var partRE = regexp.MustCompile(`timestamp(>=|<)"([^"]*)"`)

func (l *jobLogs) Post(_ context.Context, _ string, in, out any) error {
	f := in.(map[string]any)["filter"].(string)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.filters = append(l.filters, f)
	from, until := time.Time{}, time.Now().Add(time.Hour)
	for _, m := range partRE.FindAllStringSubmatch(f, -1) {
		if t, _ := time.Parse(time.RFC3339, m[2]); m[1] == "<" {
			until = t
		} else {
			from = t
		}
	}
	in1 := func(age time.Duration) bool { t := time.Now().Add(-age); return !t.Before(from) && t.Before(until) }
	if l.bad != 0 && in1(l.bad) {
		return errors.New("HTTP 503")
	}
	es := []map[string]any{}
	for _, age := range slices.Sorted(maps.Keys(l.lines)) {
		if in1(age) {
			reason, event := l.lines[age], "webhook.received"
			if reason != "queued" {
				event = "job.timeline"
			}
			es = append(es, map[string]any{"timestamp": time.Now().Add(-age).Format(time.RFC3339Nano), "insertId": age.String(),
				"jsonPayload": map[string]any{"jobvm_event": 1, "event": event, "reason": reason, "job_id": "4242", "jobvm_origin": testOrigin}})
		}
	}
	b, _ := json.Marshal(map[string]any{"entries": es})
	return json.Unmarshal(b, out)
}

// The read of one job has parts: together they have each line one time, the
// newest first. The start of the job ends the read.
func TestReadJobEvents(t *testing.T) {
	const h, day = time.Hour, 24 * time.Hour
	all := map[time.Duration]string{h: "a", 23 * h: "b", 25 * h: "c", 3 * day: "d", 5 * day: "e", 13 * day: "f"}
	with := func(age time.Duration) map[time.Duration]string { m := maps.Clone(all); m[age] = "queued"; return m }
	o := Origin{Token: testOrigin}
	for _, c := range []struct {
		name   string
		lines  map[time.Duration]string
		origin Origin
		bad    time.Duration
		max    int
		want   string // the reasons; "": an error
	}{
		{"all parts", all, o, 0, 200, "a b c d e f"},
		{"the start is in the first part", with(20 * h), o, 0, 200, "a queued b"},
		{"the start is in a later part", with(26 * h), o, 0, 200, "a b c queued"},
		// Events before the start can be in the next part.
		{"the start is at the border", with(24*h - time.Minute), o, 0, 200, "a b queued c d e f"},
		// A runner VM could write such a line.
		{"the start is not proved", with(20 * h), Origin{}, 0, 200, "a queued b c d e f"},
		{"an error of an older part", with(20 * h), o, 5 * day, 200, "a queued b"},
		{"an error", all, o, 5 * day, 200, ""},
		{"the limit", all, o, 0, 3, "a b c"},
	} {
		l := &jobLogs{lines: c.lines, bad: c.bad}
		rs, err := ReadJobEvents(t.Context(), l, c.origin, proj, "jobvm", time.Now().Add(-14*day), "4242", c.max)
		var got []string
		for _, r := range rs {
			got = append(got, r.Reason)
		}
		if s := strings.Join(got, " "); s != c.want || (err != nil) != (c.want == "") {
			t.Errorf("%s: %q, %v, want %q", c.name, s, err, c.want)
		}
		l.mu.Lock()
		for _, f := range l.filters {
			if !strings.Contains(f, `jsonPayload.job_id="4242"`) || !strings.Contains(f, `jsonPayload.install="jobvm"`) {
				t.Errorf("filter %s", f)
			}
		}
		if len(l.filters) > len(jobAges)+1 {
			t.Errorf("%s: %d calls", c.name, len(l.filters))
		}
		l.mu.Unlock()
	}
	// A short period has one part.
	l := &jobLogs{lines: all}
	if rs, err := ReadJobEvents(t.Context(), l, o, proj, "jobvm", time.Now().Add(-2*h), "4242", 200); err != nil || len(rs) != 1 || len(l.filters) != 1 {
		t.Errorf("2 hours: %d events, %d calls, %v", len(rs), len(l.filters), err)
	}
}

// The repositories are in the filter, so the limit counts only their events.
func TestReadRepoEvents(t *testing.T) {
	p := &pagedLogs{n: 3}
	if _, err := ReadRepoEvents(t.Context(), p, Origin{}, proj, "jobvm", now, "job.usage", []string{"acme/web", `a" OR "b`}, false, 200); err != nil {
		t.Fatal(err)
	}
	if f := p.filters[0]; !strings.HasSuffix(f, ` AND jsonPayload.repo=("acme/web" OR "a\" OR \"b")`) {
		t.Errorf("filter %s", f)
	}
	if s := RepoClause([]string{"a/b"}, true); s != ` AND (jsonPayload.repo=("a/b") OR NOT jsonPayload.repo:*)` {
		t.Errorf("with the events of no repository: %s", s)
	}
	if s := RepoClause(nil, true); s != "" {
		t.Errorf("no repository: %q", s)
	}
}
