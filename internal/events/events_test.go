// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/trace"
)

// TestDocsMatchCatalog checks that docs/events.md has the same events and
// reasons as Catalog, in the same order: the table and the part of each
// event.
func TestDocsMatchCatalog(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../docs/events.md")
	if err != nil {
		t.Fatal(err)
	}
	_, list, ok := strings.Cut(string(b), "\n## Event list\n")
	if !ok {
		t.Fatal("docs/events.md: no section \"Event list\"")
	}
	list, _, _ = strings.Cut(list, "\n## ")
	// The table has the names. The reasons are in the part of each event.
	var doc []Spec
	var table []Name
	lines := strings.Split(list, "\n")
	for i := 0; i < len(lines); i++ {
		if n, ok := strings.CutPrefix(lines[i], "| [`"); ok {
			n, _, _ = strings.Cut(n, "`")
			table = append(table, Name(n))
		}
		if n, ok := strings.CutPrefix(lines[i], "#### `"); ok {
			doc = append(doc, Spec{Name: Name(strings.TrimSuffix(n, "`"))})
		}
		r, ok := strings.CutPrefix(lines[i], "Reasons: ")
		if !ok || len(doc) == 0 {
			continue
		}
		for i+1 < len(lines) && lines[i+1] != "" {
			i++
			r += " " + lines[i]
		}
		for _, x := range strings.Split(strings.TrimSuffix(r, "."), ",") {
			doc[len(doc)-1].Reasons = append(doc[len(doc)-1].Reasons, Reason(strings.Trim(strings.TrimSpace(x), "`")))
		}
	}
	if len(table) != len(doc) {
		t.Fatalf("the table has %d events, the page has the parts of %d events", len(table), len(doc))
	}
	for i := range table {
		if table[i] != doc[i].Name {
			t.Errorf("row %d of the table is %s, part %d is %s", i+1, table[i], i+1, doc[i].Name)
		}
	}
	if len(doc) != len(Catalog) {
		t.Errorf("docs have %d events, the code has %d", len(doc), len(Catalog))
	}
	for i := range min(len(doc), len(Catalog)) {
		d, c := doc[i], Catalog[i]
		if d.Name != c.Name || !slices.Equal(d.Reasons, c.Reasons) {
			t.Errorf("row %d: docs %s %v, code %s %v", i+1, d.Name, d.Reasons, c.Name, c.Reasons)
		}
	}
}

func TestCatalog(t *testing.T) {
	seen := map[Name]bool{}
	for _, s := range Catalog {
		if seen[s.Name] {
			t.Errorf("event %s twice", s.Name)
		}
		seen[s.Name] = true
		if len(s.Reasons) == 0 {
			t.Errorf("event %s has no reasons", s.Name)
		}
		for _, r := range s.Reasons {
			if !Valid(s.Name, r) || r == "" || strings.ContainsAny(string(r), " /") {
				t.Errorf("event %s: bad reason %q", s.Name, r)
			}
		}
		if !Valid(s.Name, Other) {
			t.Errorf("event %s: other is not valid", s.Name)
		}
	}
	for _, op := range []string{"restore/image", "restore/snapshot", "restore/empty", "restore/fallback",
		"save/started", "save/saved", "save/throttled", "save/cap", "save/skip_rule", "save/skip_fallback", "save/error",
		"warm/ok", "warm/error", "prune/unused", "prune/repo_size", "prune/error"} {
		o, out, _ := strings.Cut(op, "/")
		r := StickyReason(o, out)
		if r == Other || !Valid(StickyOp, r) {
			t.Errorf("sticky %s: reason %q", op, r)
		}
	}
	if Valid("no.such", Other) || Known("no.such") || !Known("vm.deleted") {
		t.Error("unknown event")
	}
}

func TestEmitLine(t *testing.T) {
	var buf bytes.Buffer
	var counted []string
	at := time.Date(2026, 11, 22, 10, 15, 2, 113456789, time.FixedZone("x", 3600))
	e := &Emitter{
		Log:     slog.New(slog.NewJSONHandler(&buf, nil)),
		Count:   func(_ context.Context, ev, r string) { counted = append(counted, ev+"/"+r) },
		Install: "jobvm", Env: "production", Origin: "00112233",
		Now: func() time.Time { return at },
		LogAttrs: func(context.Context) []any {
			return []any{"trace_id", "x", "logging.googleapis.com/trace", "projects/p/traces/abc"}
		},
	}
	tid, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	sid, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	ctx := trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: tid, SpanID: sid}))
	e.Emit(ctx, Event{Name: LaunchDone, Reason: RuntimeVM, JobID: 123, RunID: 9, Repo: "acme/web",
		VM: "jobvm-123", Spot: "true", Attempt: 2, Duration: 1500 * time.Millisecond,
		Details: map[string]any{"region": "us-central1", "long": strings.Repeat("a", 500), "bad": struct{}{}, "empty": ""}})
	e.Emit(ctx, Event{Name: VMDeleted, Reason: "bogus"})
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines %q", lines)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"jobvm_event": float64(1), "event": "launch.done", "reason": "vm", "install": "jobvm", "jobvm_origin": "00112233",
		"env": "production", "job_id": "123", "run_id": "9", "repo": "acme/web", "vm": "jobvm-123", "spot": true,
		"attempt": float64(2), "duration_ms": float64(1500), "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736",
		"logging.googleapis.com/trace": "projects/p/traces/abc", "time": "2026-11-22T09:15:02.113Z", "msg": "event launch.done"}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %v, want %v", k, m[k], v)
		}
	}
	for _, k := range []string{"zone", "workflow", "runner"} {
		if _, ok := m[k]; ok {
			t.Errorf("empty field %s written", k)
		}
	}
	d := m["details"].(map[string]any)
	if d["region"] != "us-central1" || len(d["long"].(string)) != maxDetail || d["bad"] != nil || d["empty"] != nil {
		t.Errorf("details %v", d)
	}
	if !strings.Contains(lines[1], `"reason":"other"`) {
		t.Errorf("an unknown reason must become other: %s", lines[1])
	}
	if !slices.Equal(counted, []string{"launch.done/vm", "vm.deleted/other"}) {
		t.Errorf("counted %v", counted)
	}
	// The record reads back.
	r, ok := FromFields(at, m)
	if !ok || r.Event != "launch.done" || r.JobID != "123" || r.RunID != "9" || r.Duration != 1500 || r.TraceID == "" || r.Details["region"] != "us-central1" {
		t.Errorf("record %+v", r)
	}
	if _, ok := FromFields(at, map[string]any{"message": "x"}); ok {
		t.Error("a plain line is not an event")
	}
}

// The detail types of job.steps (a list of small objects) and of
// config.change (named strings) are written with their caps.
func TestEmitListAndStringMap(t *testing.T) {
	var buf bytes.Buffer
	e := &Emitter{Log: slog.New(slog.NewJSONHandler(&buf, nil))}
	var list []map[string]any
	for i := range MaxDetailList + 5 {
		list = append(list, map[string]any{"number": i, "name": strings.Repeat("n", 300), "bad": struct{}{}})
	}
	vals := map[string]string{"JOBVM_A": "1", "JOBVM_LONG": strings.Repeat("v", 500)}
	for i := range MaxDetailMap + 5 {
		vals["JOBVM_X"+strconv.Itoa(i)] = "x"
	}
	e.Emit(context.Background(), Event{Name: JobSteps, Reason: Complete, Details: map[string]any{"steps": list, "values": vals}})
	var m struct {
		Details struct {
			Steps  []map[string]any  `json:"steps"`
			Values map[string]string `json:"values"`
		} `json:"details"`
	}
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatal(err, buf.String())
	}
	s := m.Details.Steps
	if len(s) != MaxDetailList || s[1]["number"] != float64(1) || len(s[0]["name"].(string)) != maxDetail || s[0]["bad"] != nil {
		t.Errorf("steps: %d %v", len(s), s[:1])
	}
	if v := m.Details.Values; len(v) != MaxDetailMap || (v["JOBVM_LONG"] != "" && len(v["JOBVM_LONG"]) != maxDetail) {
		t.Errorf("values: %d", len(v))
	}
}

// A json.RawMessage (a checked object, for example the job profile of
// job.timeline) is in the log line. A struct value, a bad or a too large
// value is not.
func TestEmitRawJSON(t *testing.T) {
	var buf bytes.Buffer
	e := &Emitter{Log: slog.New(slog.NewJSONHandler(&buf, nil))}
	big := json.RawMessage(`{"x":"` + strings.Repeat("a", MaxDetailJSON) + `"}`)
	e.Emit(context.Background(), Event{Name: JobTimeline, Reason: Complete, Details: map[string]any{
		"profile": json.RawMessage(`{"v":1,"cpu":{"top":[{"fn":"main","ms":5}]}}`),
		"struct":  struct{ A int }{1}, "bad": json.RawMessage(`{"v":`), "big": big,
	}})
	var m struct {
		Details map[string]json.RawMessage `json:"details"`
	}
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatal(err, buf.String())
	}
	if got := string(m.Details["profile"]); got != `{"v":1,"cpu":{"top":[{"fn":"main","ms":5}]}}` {
		t.Errorf("profile = %s", got)
	}
	for _, k := range []string{"struct", "bad", "big"} {
		if _, ok := m.Details[k]; ok {
			t.Errorf("%s in the line: %s", k, m.Details[k])
		}
	}
}

// Emit is safe: a nil emitter, a nil context and a panicking counter.
func TestEmitSafe(t *testing.T) {
	var nilE *Emitter
	nilE.Emit(context.Background(), Event{Name: JobDead, Reason: Expired})
	e := &Emitter{Count: func(context.Context, string, string) { panic("boom") }}
	//nolint:staticcheck // a nil context on purpose
	e.Emit(nil, Event{Name: JobDead, Reason: Expired})
	em, mem := NewMemory()
	em.Emit(context.Background(), Event{Name: JobDead, Reason: Expired})
	if !mem.Has(JobDead, Expired) || len(mem.Reasons(JobDead)) != 1 {
		t.Errorf("memory %v", mem.Events())
	}
}

// A panic of an observer does not drop the event line: the line and a
// warning go out, and the next observer gets the event (the G9 hang of
// 2026-11-30 had no trace in the log).
func TestEmitObserverPanic(t *testing.T) {
	var buf bytes.Buffer
	e := &Emitter{Log: slog.New(slog.NewJSONHandler(&buf, nil)),
		Observe: func(Event) { panic("assignment to entry in nil map") }}
	got := 0
	e.AddObserver(func(Event) { panic("second") })
	e.AddObserver(func(Event) { got++ })
	e.Emit(context.Background(), Event{Name: LaunchDone, Reason: RuntimePool, JobID: 1})
	out := buf.String()
	if !strings.Contains(out, `"msg":"event launch.done"`) {
		t.Errorf("no event line: %s", out)
	}
	if n := strings.Count(out, "events: an observer panicked"); n != 2 {
		t.Errorf("%d panic warnings, want 2: %s", n, out)
	}
	if !strings.Contains(out, "assignment to entry in nil map") {
		t.Errorf("the warning has no panic value: %s", out)
	}
	if got != 1 {
		t.Errorf("the last observer got %d events, want 1", got)
	}
}

func TestSummarize(t *testing.T) {
	rs := []Record{
		{Event: "vm.deleted", Reason: "job_done"}, {Event: "vm.deleted", Reason: "no_runner"},
		{Event: "vm.deleted", Reason: "job_done"}, {Event: "webhook.received", Reason: "queued"},
		{Event: "zzz", Reason: "x"},
	}
	got := Summarize(rs)
	want := []Count{{"webhook.received", "queued", 1}, {"vm.deleted", "job_done", 2}, {"vm.deleted", "no_runner", 1}, {"zzz", "x", 1}}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// TestDetailsNestedMaps: a map of scalar values (the carbon estimate of
// job.timeline) and a map of int counts reach the log line. Until
// 2026-11-27 the event writer dropped them with no message.
func TestDetailsNestedMaps(t *testing.T) {
	d := details(map[string]any{
		"carbon": map[string]any{"wh": 1.5, "co2e_g": 0.4, "estimate": true, "region": "us-central1", "bad": []int{1}},
		"counts": map[string]int{"go": 3, "npm": 2},
		"empty":  map[string]any{"x": []int{1}},
	})
	c, ok := d["carbon"].(map[string]any)
	if !ok || c["wh"] != 1.5 || c["region"] != "us-central1" || c["estimate"] != true {
		t.Fatalf("carbon = %#v", d["carbon"])
	}
	if _, ok := c["bad"]; ok {
		t.Error("a list value in a nested map was kept")
	}
	if n, ok := d["counts"].(map[string]int); !ok || n["go"] != 3 {
		t.Fatalf("counts = %#v", d["counts"])
	}
	if _, ok := d["empty"]; ok {
		t.Error("a nested map with no scalar value was kept")
	}
}

// TestDetailsEdges: a NaN or an infinity does not break the log line, a
// large map of named numbers keeps the first keys in sort order, and a
// long list item is cut.
func TestDetailsEdges(t *testing.T) {
	var buf bytes.Buffer
	e := &Emitter{Log: slog.New(slog.NewJSONHandler(&buf, nil))}
	phases := map[string]int64{}
	for i := range 30 {
		phases[fmt.Sprintf("p%02d", i)] = int64(i)
	}
	e.Emit(context.Background(), Event{Name: JobTimeline, Reason: Complete, Details: map[string]any{
		"ok": 1.5, "nan": math.NaN(), "inf": math.Inf(1), "rates": []float64{0.1, math.NaN()},
		"carbon": map[string]any{"wh": math.Inf(-1), "g": 2.0}, "phases": phases,
		"names": []string{strings.Repeat("s", 500)},
	}})
	var m struct {
		Details map[string]json.RawMessage `json:"details"`
	}
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatal(err, buf.String())
	}
	if string(m.Details["ok"]) != "1.5" || string(m.Details["carbon"]) != `{"g":2}` {
		t.Fatalf("details = %s", buf.String())
	}
	for _, k := range []string{"nan", "inf", "rates"} {
		if _, ok := m.Details[k]; ok {
			t.Errorf("%s in the line", k)
		}
	}
	var p map[string]int64
	if err := json.Unmarshal(m.Details["phases"], &p); err != nil || len(p) != 20 {
		t.Fatalf("phases = %s", m.Details["phases"])
	}
	for i := range 20 {
		if _, ok := p[fmt.Sprintf("p%02d", i)]; !ok {
			t.Errorf("phases: no p%02d: %v", i, p)
		}
	}
	var names []string
	if err := json.Unmarshal(m.Details["names"], &names); err != nil || len(names) != 1 || len(names[0]) != maxDetail {
		t.Errorf("names = %s", m.Details["names"])
	}
	if d := Dropped(map[string]any{"nan": math.NaN()}); len(d) != 1 {
		t.Errorf("Dropped(NaN) = %v", d)
	}
}

// TestDropped: Dropped names each value that the log line does not get.
func TestDropped(t *testing.T) {
	got := Dropped(map[string]any{
		"ok":    "x",
		"n":     3,
		"empty": "",
		"none":  []int{},
		"dur":   time.Second,
		"ints":  []int{1},
		"rates": []float64{0.1, 0.2},
		"u8":    []uint8{1},
		"obj":   struct{ A int }{1},
		"m":     map[string]any{"a": 1, "b": []int{1}},
		"steps": []map[string]any{{"name": "x", "d": time.Second}, {"d": time.Second}},
	})
	want := []string{"dur", "m.b", "obj", "steps[].d", "u8"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// TestDetailsCutRuneSafe: a long string value is cut at a rune start.
// Before the fix the []string and the map[string]string paths (and the
// plain string paths) cut at byte maxDetail, and a cut in a 2-byte rune
// gave invalid UTF-8.
func TestDetailsCutRuneSafe(t *testing.T) {
	long := strings.Repeat("a", maxDetail-1) + "é" + "tail"
	d := details(map[string]any{
		"s":      long,
		"list":   []string{long},
		"named":  map[string]string{"k": long},
		"nested": map[string]any{"k": long},
	})
	got := []string{d["s"].(string), d["list"].([]string)[0], d["named"].(map[string]string)["k"], d["nested"].(map[string]any)["k"].(string)}
	for i, s := range got {
		if !utf8.ValidString(s) || s != long[:maxDetail-1] {
			t.Errorf("value %d: %q (%d bytes), want %d bytes of valid UTF-8", i, s, len(s), maxDetail-1)
		}
	}
}

// sourceRepo reports a test run in the JobVM source repository. The
// public CLI mirror jobvm/cli (scripts/cli-release.sh) has the Go
// packages only, without the Terraform module, the docs and the VERSION
// file of the source repository.
func sourceRepo() bool {
	_, err := os.Stat("../../../controller/go.mod")
	return err == nil
}

// needSourceRepo skips a test that reads files of the source repository
// when it runs in the CLI mirror. In the source repository a missing
// file still fails the test.
func needSourceRepo(t *testing.T) {
	t.Helper()
	if !sourceRepo() {
		t.Skip("not in the JobVM source repository (the CLI mirror has no Terraform module and docs)")
	}
}

// NeedSourceRepo is needSourceRepo for the package events_test.
func NeedSourceRepo(t *testing.T) { t.Helper(); needSourceRepo(t) }
