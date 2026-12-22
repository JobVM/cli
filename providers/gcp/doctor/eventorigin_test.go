// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

const testOrigin = "00112233445566778899aabbccddeeff"

// TestOriginFilter: each reader of the events and of the cost lines asks
// for the origin value of the controller. A runner VM can write each
// other field, but it cannot read the value.
func TestOriginFilter(t *testing.T) {
	since := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	o := Origin{Token: testOrigin, Since: time.Date(2026, 12, 22, 1, 0, 0, 0, time.UTC)}
	want := `(jsonPayload.jobvm_origin="` + testOrigin + `" OR receiveTimestamp<"2026-12-22T01:00:00Z")`
	for name, f := range map[string]string{
		"events":     EventFilter(o, "jobvm", since, "job.usage"),
		"job":        JobFilter(o, "jobvm", since, "1"),
		"webhooks":   intakeFilter(o, "jobvm", since),
		"scale sets": scaleSetFilter(o, "jobvm", since),
		"budget":     budgetFilter(o, "jobvm", since),
		"cost":       CostFilter(provider.CostQuery{Name: "jobvm", Since: since, EventOrigin: o.Token, EventOriginSince: o.Since}),
	} {
		if !strings.Contains(f, want) {
			t.Errorf("%s: no origin test: %s", name, f)
		}
	}
	// An install with no origin value (an older module) keeps its filter.
	if f := EventFilter(Origin{}, "jobvm", since, ""); strings.Contains(f, "jobvm_origin") || strings.Contains(f, "receiveTimestamp") {
		t.Errorf("no origin: %s", f)
	}
	// No valid start time: only lines with the value.
	if f := EventFilter(Origin{Token: testOrigin}, "jobvm", since, ""); !strings.HasSuffix(f, ` AND jsonPayload.jobvm_origin="`+testOrigin+`"`) {
		t.Errorf("no start time: %s", f)
	}
}

func TestOriginOfFacts(t *testing.T) {
	env := []string{"JOBVM_PROJECT=p", OriginEnv + "=" + testOrigin, OriginSinceEnv + "=2026-12-22T01:00:00Z"}
	o := InsideFacts(env, nil).Origin()
	if o.Token != testOrigin || o.Since.Format(time.RFC3339) != "2026-12-22T01:00:00Z" {
		t.Errorf("origin %v", o.Since)
	}
	if o := InsideFacts(env[:1], nil).Origin(); o.Token != "" {
		t.Error("an origin with no env")
	}
}

// TestReadLogsDropsOrigin: the value does not go to a report, an archive
// or a support file.
func TestReadLogsDropsOrigin(t *testing.T) {
	f := newFake()
	f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": []any{
		map[string]any{"timestamp": ts(0), "jsonPayload": map[string]any{"jobvm_event": 1, "event": "job.usage", events.OriginField: testOrigin}}}})
	es, err := ReadLogs(context.Background(), f, "p", "f", 10)
	if err != nil || len(es) != 1 {
		t.Fatalf("%v %v", es, err)
	}
	if _, ok := es[0].JSONPayload[events.OriginField]; ok {
		t.Error("the entry still has the origin value")
	}
}

// originLogs has the times of the lines with no origin value and with it
// (minutes before now), and answers a read with the time limits of the
// filter.
type originLogs struct {
	now           time.Time
	without, with []int
}

func (o *originLogs) Get(context.Context, string, any) error { return nil }

var timeLimit = regexp.MustCompile(` timestamp(>=|<=)"([^"]+)"`)

func (o *originLogs) Post(_ context.Context, _ string, in, out any) error {
	body := in.(map[string]any)
	f := body["filter"].(string)
	mins := o.with
	if strings.Contains(f, "NOT jsonPayload.jobvm_origin") {
		mins = o.without
	}
	es := []map[string]any{}
	for _, m := range mins { // newest first
		at, ok := o.now.Add(-time.Duration(m)*time.Minute), true
		for _, l := range timeLimit.FindAllStringSubmatch(f, -1) {
			lim, err := time.Parse(time.RFC3339, l[2])
			if err != nil {
				return err
			}
			ok = ok && (l[1] == ">=" && !at.Before(lim) || l[1] == "<=" && !at.After(lim))
		}
		if ok && len(es) < body["pageSize"].(int) {
			es = append(es, map[string]any{"timestamp": at.Format(time.RFC3339Nano), "logName": "l", "jsonPayload": map[string]any{"jobvm_event": 1}})
		}
	}
	b, _ := json.Marshal(map[string]any{"entries": es})
	return json.Unmarshal(b, out)
}

func TestEventOriginCheck(t *testing.T) {
	now := time.Now().UTC()
	env := []string{"JOBVM_PROJECT=p", OriginEnv + "=" + testOrigin, OriginSinceEnv + "=2026-01-01T00:00:00Z"}
	const older = "an older controller"
	for _, c := range []struct {
		name          string
		env           []string
		without, with []int
		status        provider.Status
		message       string
	}{
		{"older module", env[:1], nil, nil, provider.Skip, "no event origin"},
		{"clean", env, nil, []int{1, 2, 3}, provider.Pass, ""},
		{"false entries", env, []int{10, 20}, []int{5, 15, 30}, provider.Warn, "2 log entries in 24 h look like events of this install, but the controller did not"},
		{"one false entry", env, []int{10}, []int{5, 30}, provider.Warn, "1 log entries in 24 h look like events of this install, but the controller did not"},
		{"old controller image", env, []int{1, 2}, nil, provider.Warn, older},
		// The first apply made the value and then failed. The next apply, one
		// day later, made the new revision.
		{"late rollout", env, []int{60, 120}, []int{1, 30}, provider.Warn, older},
		// The traffic went back to an older revision.
		{"rollback of the revision", env, []int{1, 30}, []int{60, 120}, provider.Warn, older},
	} {
		t.Run(c.name, func(t *testing.T) {
			ck := &Checker{API: &originLogs{now: now, without: c.without, with: c.with}, F: InsideFacts(c.env, nil)}
			r := ck.eventOrigin(context.Background())
			if r.Status != c.status || !strings.Contains(r.Reason, c.message) {
				t.Errorf("%s %q", r.Status, r.Reason)
			}
			if strings.Contains(r.Reason+r.Fix+strings.Join(r.Details, ""), testOrigin) {
				t.Error("the result has the origin value")
			}
		})
	}
}
