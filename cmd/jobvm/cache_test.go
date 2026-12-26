// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/cachehealth"
	"github.com/jobvm/cli/internal/events"
)

func TestCacheReportCmd(t *testing.T) {
	at := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	old := eventSource
	t.Cleanup(func() { eventSource = old })
	var mu sync.Mutex // the reads run at the same time
	var asked []string
	eventSource = func(_ context.Context, c common, since time.Time, event string, max int, _ ...string) ([]events.Record, error) {
		mu.Lock()
		asked = append(asked, event)
		mu.Unlock()
		if d := time.Since(since); d < 13*24*time.Hour || d > 15*24*time.Hour {
			t.Errorf("since %v", since)
		}
		var rs []events.Record
		for i := range 5 {
			at := at.Add(time.Duration(i) * 7 * time.Hour) // 2 days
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
	code, err := run(context.Background(), []string{"cache", "report", "--project", "proj-p1", "--since", "14d"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	s := out.String()
	for _, want := range []string{"acme/web", "deps-*", "key_churn", "hashFiles", "5 saves", "saving not measured",
		"saves at least ", "(partly measured, ", "\nTotal: at least "} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %q:\n%s", want, s)
		}
	}
	slices.Sort(asked)
	if strings.Join(asked, ",") != "cache.op,job.timeline" {
		t.Errorf("events read %v", asked)
	}
	out.Reset()
	if code, err := run(context.Background(), []string{"cache", "report", "--project", "proj-p1", "--json"}, &out); err != nil || code != 0 {
		t.Fatalf("json: %d %v", code, err)
	}
	var rep cacheReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || len(rep.Groups) != 1 || rep.Groups[0].Saves != 5 || len(rep.Findings) == 0 {
		t.Fatalf("json %+v %v", rep, err)
	}
	if code, _ := run(context.Background(), []string{"cache", "nope"}, &out); code != 2 {
		t.Errorf("unknown subcommand: code %d", code)
	}
}

// TestCacheReportNotMeasured: a total of findings with no known saving is
// not "0.0 minutes".
func TestCacheReportNotMeasured(t *testing.T) {
	var out bytes.Buffer
	printCacheReport(&out, cacheReport{Report: cachehealth.Report{Ops: 1, Jobs: 1, Groups: []cachehealth.Group{{}}, Findings: []cachehealth.Finding{{Kind: "never_hit", Basis: cachehealth.BasisNoData}}}})
	for _, want := range []string{"1 cache event, 1 job time, 1 key family\n", "saving not measured", "\nTotal: not measured.\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	printCacheReport(&out, cacheReport{Report: cachehealth.Report{Ops: 1, Groups: []cachehealth.Group{{}}, Findings: []cachehealth.Finding{{Kind: "never_hit", Events: 12, EventDays: 1, NotEnough: true}}}})
	if !strings.Contains(out.String(), "not enough data yet (12 cache events on 1 day)") {
		t.Errorf("few data:\n%s", out.String())
	}
	if strings.Contains(out.String(), "0.0 min") {
		t.Errorf("a number for a saving that is not known:\n%s", out.String())
	}
}

// TestCacheReportNoSaving: a measured saving of 0 is "no saving", and a small
// saving is "under 0.1 minutes". Neither is "about 0.0".
func TestCacheReportNoSaving(t *testing.T) {
	zero := cachehealth.Finding{Kind: "no_restore_keys", Basis: cachehealth.BasisUpperBound}
	small := cachehealth.Finding{Kind: "duplicate_content", Basis: cachehealth.BasisMeasured, Minutes30d: 0.04}
	none := cachehealth.Finding{Kind: "save_refused", Basis: cachehealth.BasisNoData}
	for _, c := range []struct {
		fs    []cachehealth.Finding
		total float64
		want  []string
	}{
		{[]cachehealth.Finding{zero}, 0, []string{"no_restore_keys  -  -  no saving\n", "\nTotal: no saving in the measured times.\n"}},
		{[]cachehealth.Finding{zero, none}, 0, []string{"\nTotal: no saving in the measured times. Some savings are not measured.\n"}},
		{[]cachehealth.Finding{small, zero}, 0.04, []string{"saves under 0.1 min per 30 days (measured", "\nTotal: under 0.1 minutes of job time"}},
	} {
		var out bytes.Buffer
		printCacheReport(&out, cacheReport{Report: cachehealth.Report{Ops: 1, Jobs: 1, Groups: []cachehealth.Group{{}}, Minutes30d: c.total, Findings: c.fs}})
		for _, want := range c.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("output lacks %q:\n%s", want, out.String())
			}
		}
		if strings.Contains(out.String(), "0.0 min") {
			t.Errorf("0.0 minutes:\n%s", out.String())
		}
	}
}
