// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

func TestEventsCmd(t *testing.T) {
	at := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	var gotEvent string
	var gotSince time.Time
	old := eventSource
	t.Cleanup(func() { eventSource = old })
	eventSource = func(_ context.Context, c common, since time.Time, event string, max int, _ ...string) ([]events.Record, error) {
		if c.name != "ci" || c.project != "proj-p1" {
			t.Errorf("install %s project %s", c.name, c.project)
		}
		gotEvent, gotSince = event, since
		return []events.Record{
			{Time: at, Event: "vm.deleted", Reason: "no_runner", VM: "ci-5", JobID: "5"},
			{Time: at.Add(-time.Minute), Event: "vm.deleted", Reason: "no_runner", VM: "ci-4"},
			{Time: at.Add(-2 * time.Minute), Event: "vm.deleted", Reason: "job_done", VM: "ci-3"},
		}, nil
	}
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"events", "--project", "proj-p1", "--name", "ci", "--since", "2h", "--event", "vm.deleted", "--list", "2"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	if gotEvent != "vm.deleted" || time.Since(gotSince) < 119*time.Minute || time.Since(gotSince) > 121*time.Minute {
		t.Errorf("event %q since %v", gotEvent, gotSince)
	}
	s := out.String()
	for _, want := range []string{"since", ": 3", "vm.deleted  no_runner  2", "vm.deleted  job_done   1", "ci-5", "ci-4"} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "ci-3") {
		t.Errorf("--list 2 printed 3 events:\n%s", s)
	}
	out.Reset()
	if code, err := run(context.Background(), []string{"events", "--project", "proj-p1", "--name", "ci", "--json"}, &out); err != nil || code != 0 {
		t.Fatalf("json: %d %v", code, err)
	}
	var rep eventsReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || rep.Read != 3 || len(rep.Counts) != 2 || rep.Counts[0].N != 2 || rep.Events != nil {
		t.Errorf("json %+v %v", rep, err)
	}
	if code, err := run(context.Background(), []string{"events", "--project", "proj-p1", "--event", "no.such"}, &out); err == nil || code != 2 {
		t.Errorf("unknown event: %d %v", code, err)
	}
}

func TestEventFilter(t *testing.T) {
	f := gcpdoctor.EventFilter(gcpdoctor.Origin{}, "ci", time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC), "job.dead")
	for _, want := range []string{`jsonPayload.jobvm_event>=1`, `jsonPayload.install="ci"`, `timestamp>="2026-11-22T00:00:00Z"`, `jsonPayload.event="job.dead"`} {
		if !strings.Contains(f, want) {
			t.Errorf("filter %s lacks %s", f, want)
		}
	}
}

// noRunViewer is an account with no right to read the Cloud Run service.
type noRunViewer struct{ gets atomic.Int32 }

func (n *noRunViewer) Get(context.Context, string, any) error {
	n.gets.Add(1)
	return errors.New("HTTP 403")
}
func (n *noRunViewer) Post(context.Context, string, any, any) error { return nil }

// onceName is a new install name for each run of a test: readOrigin reads the
// origin of an install one time in a process (go test -count=2).
func onceName(s string) string { return fmt.Sprintf("%s-%d", s, time.Now().UnixNano()) }

// TestReadOriginOnce: a command with several reads asks for the origin and
// prints the note one time, and it still reads the lines.
func TestReadOriginOnce(t *testing.T) {
	api := &noRunViewer{}
	c := common{project: "p", region: "r", name: onceName("origin-once")}
	for range 2 {
		if o := readOrigin(t.Context(), api, c); o.Clause() != "" {
			t.Errorf("clause %q", o.Clause())
		}
	}
	if n := api.gets.Load(); n != 2 { // the service and its revisions
		t.Errorf("%d reads, want 2", n)
	}
}

// serviceOnly can read the Cloud Run service, but not its revisions.
type serviceOnly struct{ noRunViewer }

func (s *serviceOnly) Get(ctx context.Context, url string, out any) error {
	if strings.Contains(url, "/revisions") {
		return s.noRunViewer.Get(ctx, url, out)
	}
	return json.Unmarshal([]byte(`{"template":{"containers":[{"env":[
		{"name":"JOBVM_EVENT_ORIGIN_TOKEN","value":"v"},
		{"name":"JOBVM_EVENT_ORIGIN_SINCE","value":"2026-12-22T02:00:00Z"}]}]}}`), out)
}

// TestReadOriginNoRevisions: with no right to list the revisions, the
// reader still asks for the present value.
func TestReadOriginNoRevisions(t *testing.T) {
	o := readOrigin(t.Context(), &serviceOnly{}, common{project: "p", region: "r", name: "no-revisions"})
	if want := ` AND (jsonPayload.jobvm_origin="v" OR receiveTimestamp<"2026-12-22T02:00:00Z")`; o.Clause() != want {
		t.Errorf("clause %q, want %q", o.Clause(), want)
	}
}

// TestEventsPartial: a read that the quota stops gives the newest events and
// says from when. With --max it is an error: the user asks for that number.
func TestEventsPartial(t *testing.T) {
	at := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	old := eventSource
	t.Cleanup(func() { eventSource = old })
	var err error
	var keep []string
	eventSource = func(ctx context.Context, _ common, _ time.Time, _ string, _ int, k ...string) ([]events.Record, error) {
		keep = k
		return []events.Record{{Time: at, Event: "vm.deleted", Reason: "job_done", VM: "ci-5"},
			{Time: at.Add(-time.Hour), Event: "vm.deleted", Reason: "job_done", VM: "ci-4"}}, err
	}
	cmd := func(args ...string) (string, error) {
		var out bytes.Buffer
		_, err := run(t.Context(), append([]string{"events", "--project", "proj-p1"}, args...), &out)
		return out.String(), err
	}
	whole, e := cmd()
	if e != nil || strings.Contains(whole, "Note:") || len(keep) != 1 {
		t.Errorf("a whole read: keep %q, %v\n%s", keep, e, whole)
	}
	if _, e := cmd("--list", "1"); e != nil || keep != nil {
		t.Errorf("--list needs all details: %q, %v", keep, e)
	}
	err = fmt.Errorf("read: %w", core.ErrReadQuota)
	if s, e := cmd(); e != nil || !strings.Contains(s, "stopped at 2 events (the newest, from 2026-11-22 09:00 UTC)") {
		t.Errorf("a part: %v\n%s", e, s)
	}
	if s, e := cmd("--json"); e != nil || !strings.Contains(s, `"oldest_read": "2026-11-22T09:00:00Z"`) {
		t.Errorf("json: %v\n%s", e, s)
	}
	// The oldest event has no repository: it counts for the time of the read.
	if s, e := cmd("--json", "--repo", "acme/web"); e != nil || !strings.Contains(s, `"oldest_read": "2026-11-22T09:00:00Z"`) {
		t.Errorf("json with --repo: %v\n%s", e, s)
	}
	if s, e := cmd("--max", "50"); !errors.Is(e, core.ErrReadQuota) {
		t.Errorf("--max: %v\n%s", e, s)
	}
	err = errors.New("HTTP 500")
	if s, e := cmd(); e == nil {
		t.Errorf("another error is no part:\n%s", s)
	}
}
