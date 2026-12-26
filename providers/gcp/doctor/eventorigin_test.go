// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"fmt"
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
		"cost":       CostFilter(provider.CostQuery{Name: "jobvm", Since: since, EventOrigin: o.Clause()}),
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
	o, err := InsideFacts(env, nil).Origin(t.Context(), newFake())
	if err == nil {
		t.Error("no error of the revisions")
	}
	if o.Token != testOrigin || o.Since.Format(time.RFC3339) != "2026-12-22T01:00:00Z" {
		t.Errorf("origin %v", o.Since)
	}
	if o, err := InsideFacts(env[:1], nil).Origin(t.Context(), newFake()); o.Token != "" || err != nil {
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
	if o := (Origin{Token: testOrigin}); !o.Wrote(es[0]) || (Origin{Token: "x", Since: time.Now()}).Wrote(es[0]) || (Origin{}).Wrote(es[0]) {
		t.Error("Wrote: the value of the entry is the test, and an entry with no receive time is not old")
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
	filters       []string
	revs          []any // the answer for the revisions, newest first
}

func (o *originLogs) Get(_ context.Context, _ string, out any) error {
	b, _ := json.Marshal(map[string]any{"revisions": o.revs})
	return json.Unmarshal(b, out)
}

var timeLimit = regexp.MustCompile(` timestamp(>=|<=)"([^"]+)"`)

func (o *originLogs) Post(_ context.Context, _ string, in, out any) error {
	body := in.(map[string]any)
	f := body["filter"].(string)
	o.filters = append(o.filters, f)
	mins := o.with
	if strings.Contains(f, "AND NOT (") {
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
		{"false entries", env, []int{10, 20}, []int{5, 15, 30}, provider.Warn, "2 log entries in 24 h look like events or cost lines of this install, but the controller did not"},
		{"one false entry", env, []int{10}, []int{5, 30}, provider.Warn, "1 log entries in 24 h look like events or cost lines of this install, but the controller did not"},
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

// revisionsURL is the list of the controller revisions of the test install.
const revisionsURL = runAPI + "projects/p1/locations/us-central1/services/jobvm-controller/revisions"

// testRevision is one Cloud Run revision with the origin env. An empty
// token and an empty since: an older module.
func testRevision(created, token, since string) map[string]any {
	env := []any{map[string]any{"name": "JOBVM_PROJECT", "value": proj}}
	if since != "" {
		env = append(env, map[string]any{"name": OriginSinceEnv, "value": since})
		env = append(env, map[string]any{"name": OriginEnv, "value": token})
	}
	return map[string]any{"createTime": created, "containers": []any{map[string]any{"env": env}}}
}

func originEnv(token, since string) []string {
	return []string{"JOBVM_PROJECT=" + proj, "JOBVM_REGION=" + reg, OriginEnv + "=" + token, OriginSinceEnv + "=" + since}
}

var (
	reOriginAtom  = regexp.MustCompile(`jsonPayload\.jobvm_origin="([^"]*)"`)
	reReceiveAtom = regexp.MustCompile(`receiveTimestamp(<|>=)"([^"]*)"`)
	reAnd         = regexp.MustCompile(`[TF]( AND [TF])+`)
	reOr          = regexp.MustCompile(`\(([TF]( OR [TF])*)\)`)
)

// accepts evaluates an origin clause for a line with this origin value
// and this receive time.
func accepts(t *testing.T, clause, token, received string) bool {
	t.Helper()
	tf := func(b bool) string {
		if b {
			return "T"
		}
		return "F"
	}
	at, err := time.Parse(time.RFC3339, received)
	if err != nil {
		t.Fatal(err)
	}
	s := reOriginAtom.ReplaceAllStringFunc(strings.TrimPrefix(clause, " AND "), func(m string) string {
		return tf(token != "" && reOriginAtom.FindStringSubmatch(m)[1] == token)
	})
	s = reReceiveAtom.ReplaceAllStringFunc(s, func(m string) string {
		p := reReceiveAtom.FindStringSubmatch(m)
		lim, err := time.Parse(time.RFC3339, p[2])
		if err != nil {
			t.Fatal(err)
		}
		return tf(at.Before(lim) == (p[1] == "<"))
	})
	for range 20 {
		s = reAnd.ReplaceAllStringFunc(s, func(m string) string { return tf(!strings.Contains(m, "F")) })
		s = reOr.ReplaceAllStringFunc(s, func(m string) string { return tf(strings.Contains(m, "T")) })
	}
	if s != "T" && s != "F" {
		t.Fatalf("cannot evaluate %s: %s", clause, s)
	}
	return s == "T"
}

// TestOriginRenewed: a new origin value has a new start time. The readers
// must still ignore the false lines that they ignored before it, and they
// must keep the true lines of the earlier values and of a controller with
// no value. The revisions of the Cloud Run service have the earlier values.
func TestOriginRenewed(t *testing.T) {
	const v1, v2, v3 = "value1", "value2", "value3"
	older := testRevision("2026-12-20T00:00:00Z", "", "")
	first := testRevision("2026-12-22T01:04:00Z", v1, "2026-12-22T02:03:55Z")
	type line struct {
		what, token, received string
		want                  bool
	}
	base := []line{
		{"the controller 1.1.0 before the first start", "", "2026-12-21T12:00:00Z", true},
		{"a false line after the first start", "", "2026-12-22T02:30:00Z", false},
		{"a false line with a wrong value", "guess", "2026-12-22T02:30:00Z", false},
	}
	for _, c := range []struct {
		name  string
		revs  []any // newest first
		token string
		since string
		lines []line
	}{
		{"no renewal", []any{first, older}, v1, "2026-12-22T02:03:55Z", []line{
			{"new line", v1, "2026-12-22T05:00:00Z", true},
		}},
		{"replace", []any{testRevision("2026-12-22T03:00:10Z", v2, "2026-12-22T04:00:00Z"), first, older}, v2, "2026-12-22T04:00:00Z", []line{
			{"line of the first value", v1, "2026-12-22T02:30:00Z", true},
			{"line of the old revision during the rollout", v1, "2026-12-22T03:01:00Z", true},
			{"the first value after the new start: it can be known", v1, "2026-12-22T04:30:00Z", false},
			{"a false line in the first hour of the new value", "", "2026-12-22T03:30:00Z", false},
			{"new line", v2, "2026-12-22T03:30:00Z", true},
			{"new line later", v2, "2026-12-23T03:30:00Z", true},
		}},
		{"rollback to 1.1.0 and upgrade", []any{
			testRevision("2026-12-22T09:00:10Z", v2, "2026-12-22T10:00:00Z"),
			testRevision("2026-12-22T06:00:00Z", "", ""),
			first, older}, v2, "2026-12-22T10:00:00Z", []line{
			{"line of the first value", v1, "2026-12-22T05:00:00Z", true},
			{"a false line just before the rollback", "", "2026-12-22T05:59:59Z", false},
			{"the controller 1.1.0 after the rollback", "", "2026-12-22T07:00:00Z", true},
			{"a false line after the new start", "", "2026-12-22T10:30:00Z", false},
			{"new line", v2, "2026-12-22T09:30:00Z", true},
		}},
		{"an image of 1.1.0 and back: the same value, a new start time", []any{
			testRevision("2026-12-22T09:00:10Z", v1, "2026-12-22T10:00:00Z"),
			testRevision("2026-12-22T06:00:00Z", "", "2026-12-22T07:00:00Z"),
			first, older}, v1, "2026-12-22T10:00:00Z", []line{
			{"true line", v1, "2026-12-22T05:00:00Z", true},
			{"the controller 1.1.0", "", "2026-12-22T07:00:00Z", true},
			{"new line", v1, "2026-12-22T11:00:00Z", true},
		}},
		{"two renewals", []any{
			testRevision("2026-12-22T09:00:10Z", v3, "2026-12-22T10:00:00Z"),
			testRevision("2026-12-22T06:00:00Z", "", ""),
			testRevision("2026-12-22T04:00:00Z", v2, "2026-12-22T05:00:00Z"),
			first, older}, v3, "2026-12-22T10:00:00Z", []line{
			{"line of the first value", v1, "2026-12-22T03:00:00Z", true},
			{"line of the second value", v2, "2026-12-22T05:30:00Z", true},
			{"a false line of the second value", "", "2026-12-22T05:30:00Z", false},
			{"the controller 1.1.0", "", "2026-12-22T07:00:00Z", true},
			{"new line", v3, "2026-12-22T11:00:00Z", true},
		}},
		// The newest value is only in the template of the service: Cloud Run
		// did not make its revision yet.
		{"no revision of the new value", []any{first, older}, v2, "2026-12-22T04:00:00Z", []line{
			{"line of the first value", v1, "2026-12-22T02:30:00Z", true},
			{"new line", v2, "2026-12-22T05:00:00Z", true},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake()
			// Two pages.
			f.set("GET", revisionsURL, map[string]any{"revisions": c.revs[:1], "nextPageToken": "n 2"})
			f.set("GET", revisionsURL+"?pageSize=100&fields=nextPageToken,revisions(createTime,containers(env(name,value)))&pageToken=n+2", map[string]any{"revisions": c.revs[1:]})
			o, err := InsideFacts(originEnv(c.token, c.since), nil).Origin(t.Context(), f)
			if err != nil {
				t.Fatal(err)
			}
			for _, l := range append(append([]line{}, base...), c.lines...) {
				if got := accepts(t, o.Clause(), l.token, l.received); got != l.want {
					t.Errorf("%s: accepted %v, want %v\n%s", l.what, got, l.want, o.Clause())
				}
				at, _ := time.Parse(time.RFC3339, l.received)
				if got := o.Wrote(LogEntry{origin: l.token, ReceiveTime: at}); got != l.want {
					t.Errorf("%s: Wrote %v, want %v", l.what, got, l.want)
				}
			}
		})
	}
}

// TestOriginStartCorrected: the command of docs/events.md for a start time
// that is too early makes a new start time for the same value. The lines
// of the old controller before it must come back.
func TestOriginStartCorrected(t *testing.T) {
	f := newFake()
	f.set("GET", revisionsURL, map[string]any{"revisions": []any{
		testRevision("2026-12-23T09:00:00Z", testOrigin, "2026-12-23T10:00:00Z"),
		testRevision("2026-12-23T08:00:00Z", testOrigin, "2026-12-22T02:00:00Z"),
		testRevision("2026-12-20T00:00:00Z", "", "")}})
	o, err := InsideFacts(originEnv(testOrigin, "2026-12-23T10:00:00Z"), nil).Origin(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	if want := ` AND (jsonPayload.jobvm_origin="` + testOrigin + `" OR receiveTimestamp<"2026-12-23T10:00:00Z")`; o.Clause() != want {
		t.Errorf("clause %s, want %s", o.Clause(), want)
	}
}

// TestOriginHistoryRead: one read of the revisions for all readers of a
// process. An error is not kept, and the readers then use the start time
// of the present value. The list stops at the revisions from before the
// first module with an origin value.
func TestOriginHistoryRead(t *testing.T) {
	f := newFake()
	f.set("GET", revisionsURL, &HTTPError{Code: 403, Msg: "denied"})
	facts := InsideFacts(originEnv("value2", "2026-12-22T04:00:00Z"), nil)
	o, err := facts.Origin(t.Context(), f)
	if !IsDenied(err) || !accepts(t, o.Clause(), "", "2026-12-22T03:00:00Z") {
		t.Errorf("no right to read the revisions: %v, %s", err, o.Clause())
	}
	f.set("GET", revisionsURL, map[string]any{"nextPageToken": "n", "revisions": []any{
		testRevision("2026-12-22T03:00:00Z", "value2", "2026-12-22T04:00:00Z"),
		testRevision("2026-12-22T01:00:00Z", "value1", "2026-12-22T02:00:00Z"),
		testRevision("2026-12-01T00:00:00Z", "", "")}})
	f.calls = nil
	for range 3 {
		o, err = facts.Origin(t.Context(), f)
		if err != nil || accepts(t, o.Clause(), "", "2026-12-22T03:00:00Z") {
			t.Errorf("%v, %s", err, o.Clause())
		}
	}
	if len(f.calls) != 1 {
		t.Errorf("reads: %q", f.calls)
	}
	// An older module has no value: no read.
	f.calls = nil
	if o, err := InsideFacts(originEnv("", ""), nil).Origin(t.Context(), f); err != nil || o.Clause() != "" || len(f.calls) != 0 {
		t.Errorf("older module: %v %q %q", err, o.Clause(), f.calls)
	}
}

// TestOriginManyRenewals: with more settings than originMaxSettings, the
// newest ones count, and the filter is shorter than the limit of Cloud
// Logging (20000 characters).
func TestOriginManyRenewals(t *testing.T) {
	at := func(h int) string {
		return time.Date(2026, 12, 21, h, 0, 0, 0, time.UTC).Format(time.RFC3339)
	}
	token := func(i int) string { return fmt.Sprintf("%032d", i) }
	const n = 100
	var revs []any // newest first
	for i := n; i > 0; i-- {
		revs = append(revs, testRevision(at(2*i), token(i), at(2*i+1)))
	}
	f := newFake()
	f.set("GET", revisionsURL, map[string]any{"revisions": revs})
	o, err := InsideFacts(originEnv(token(n), at(2*n+1)), nil).Origin(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	c := o.Clause()
	if !accepts(t, c, token(n-1), at(2*n)) || accepts(t, c, "", at(2*n)) {
		t.Error("the newest renewals are not in the filter")
	}
	if len(c) > 15000 {
		t.Errorf("the filter part has %d characters", len(c))
	}
}

// TestReadOriginHistory: the CLI reads the value of the service and the
// earlier values of its revisions.
func TestReadOriginHistory(t *testing.T) {
	f := healthy("http://x", map[string]any{"name": OriginEnv, "value": "value2"}, map[string]any{"name": OriginSinceEnv, "value": "2026-12-22T04:00:00Z"})
	f.set("GET", revisionsURL, map[string]any{"revisions": []any{
		testRevision("2026-12-22T03:00:00Z", "value2", "2026-12-22T04:00:00Z"),
		testRevision("2026-12-22T01:00:00Z", "value1", "2026-12-22T02:00:00Z")}})
	o, err := ReadOrigin(t.Context(), f, proj, reg, "jobvm")
	if err != nil || accepts(t, o.Clause(), "", "2026-12-22T03:00:00Z") || !accepts(t, o.Clause(), "value1", "2026-12-22T03:00:00Z") {
		t.Errorf("%v %s", err, o.Clause())
	}
}

// TestEventOriginCheckFilter: the check counts the lines that the readers
// ignore: the events and the cost lines, also in the first hour of a new
// value.
func TestEventOriginCheckFilter(t *testing.T) {
	l := &originLogs{now: time.Now().UTC(), without: []int{10}, with: []int{5, 30}}
	ck := &Checker{API: l, F: InsideFacts(originEnv(testOrigin, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)), nil)}
	if r := ck.eventOrigin(t.Context()); r.Status != provider.Warn {
		t.Errorf("%s %q", r.Status, r.Reason)
	}
	want := `resource.type="cloud_run_revision" AND ((jsonPayload.jobvm_event>=1 AND jsonPayload.install="jobvm") OR ` +
		`(resource.labels.service_name=("jobvm-controller" OR "jobvm-tasks") AND jsonPayload.message="cost: job estimate")) AND timestamp>=`
	for _, f := range l.filters {
		if !strings.HasPrefix(f, want) {
			t.Errorf("filter %s, want %s", f, want)
		}
	}
	if !strings.Contains(l.filters[0], " AND NOT (jsonPayload.jobvm_origin=") {
		t.Errorf("filter %s", l.filters[0])
	}
}

// TestEventOriginCheckRenewed: after a new value, the true lines of the
// earlier value are not false lines, and they show that a controller of
// this version ran.
func TestEventOriginCheckRenewed(t *testing.T) {
	l := &originLogs{now: time.Now().UTC(), without: []int{10}, with: []int{5, 30}, revs: []any{
		testRevision("2026-12-22T03:00:00Z", testOrigin, "2026-12-22T04:00:00Z"),
		testRevision("2026-12-22T01:00:00Z", "value1", "2026-12-22T02:00:00Z")}}
	ck := &Checker{API: l, F: InsideFacts(originEnv(testOrigin, "2026-12-22T04:00:00Z"), nil)}
	if r := ck.eventOrigin(t.Context()); r.Status != provider.Warn || strings.Contains(r.Reason+strings.Join(r.Details, ""), "value1") {
		t.Errorf("%s %q", r.Status, r.Reason)
	}
	if len(l.filters) != 3 {
		t.Fatalf("%d reads, want 3", len(l.filters))
	}
	for _, f := range l.filters {
		if !strings.Contains(f, `(jsonPayload.jobvm_origin="value1" AND receiveTimestamp<"2026-12-22T04:00:00Z")`) {
			t.Errorf("no earlier value: %s", f)
		}
	}
}
