// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/textcut"
	"go.opentelemetry.io/otel/trace"
)

// Event is one decision. Only Name and Reason are required. Empty fields
// are not written.
type Event struct {
	Name   Name
	Reason Reason

	// The GitHub job, when the event has one.
	JobID    int64
	RunID    int64
	Repo     string // owner/name
	Workflow string
	JobName  string

	// The runner side, when the event has one.
	Runner      string // the runner name
	VM          string // the VM name
	Zone        string
	MachineType string
	Spot        string // "true", "false" or "" (unknown)
	Runtime     string // vm, pool, serverless or worker

	Attempt  int           // the launch or re-run attempt
	Duration time.Duration // the time of the step
	// Details holds a few fields for this event only. Use names and small
	// values: strings, numbers and booleans. Never put a secret, a token,
	// the log text of a job or the value of an environment variable here.
	// A field has one type in all events: the BigQuery sink has one table
	// (TestDetailFieldHasOneType). Each key of a map is a column there, and a
	// table has at most 10,000 columns: no key comes from a job, a workflow
	// file or a repository. Use a list of objects with a name.
	Details map[string]any

	// At is the time of the log line. Emit sets it before it calls the
	// observers, so that a store of the events has the same time as the log.
	At time.Time `json:"-"`
}

// Emitter writes events. A nil *Emitter writes nothing.
type Emitter struct {
	// Log gets one JSON line for each event. Nil: no line.
	Log *slog.Logger
	// Count adds 1 to jobvm_events_total{event,reason}
	// (telemetry.Telemetry.Event). Nil: no count.
	Count func(ctx context.Context, event, reason string)
	// LogAttrs returns the log fields that link the line to the trace
	// (telemetry.Telemetry.LogAttrs). Nil: only trace_id.
	LogAttrs func(ctx context.Context) []any
	// Observe gets each event after the reason check (the daily summary
	// of internal/vendortel). It must be fast and must not block. Nil:
	// nothing.
	Observe func(ev Event)
	Install string // the install name
	// Origin is the value of the field OriginField. Empty: no field.
	Origin string
	Env    string // the environment label
	Now    func() time.Time

	mem *Memory // tests

	// extra gets each event after Observe. AddObserver adds to it while
	// other goroutines emit, so a mutex guards it.
	mu    sync.RWMutex
	extra []func(Event)
}

// AddObserver adds f after Observe. It is safe while other goroutines
// call Emit. f must be fast and must not block.
func (e *Emitter) AddObserver(f func(Event)) {
	e.mu.Lock()
	e.extra = append(e.extra, f)
	e.mu.Unlock()
}

// observe runs one observer. A panic of the observer stops only that
// observer: the event still gets its log line, and the panic gets a
// warning. Before, the recover of Emit dropped the line and the panic
// with no trace. That hid the G9 hang of 2026-11-30: an observer
// panicked with its mutex held, and each later event that needed the
// mutex waited for ever.
func (e *Emitter) observe(f func(Event), ev Event) {
	defer func() {
		if r := recover(); r != nil && e.Log != nil {
			e.Log.Warn("events: an observer panicked; the observer skips this event",
				"event", string(ev.Name), "reason", string(ev.Reason), "panic", fmt.Sprint(r))
		}
	}()
	f(ev)
}

// maxDetail limits a string value in Details (bytes; a cut never splits
// a rune).
const maxDetail = 200

// MaxDetailList is the most items of a list of objects in Details
// ([]map[string]any, for example the steps of job.steps). MaxDetailMap is
// the most keys of named strings in Details (map[string]string, for
// example the setting values of config.change).
const (
	MaxDetailList = 60
	MaxDetailMap  = 64
)

// MaxDetailJSON is the most bytes of a json.RawMessage in Details: an
// object that the caller checked already, for example the job profile
// and the health report of job.timeline. A larger or bad value is dropped.
const MaxDetailJSON = 32 << 10

// Emit writes one event: a log line and a count. It never blocks the
// caller on a remote call, never panics and returns no error.
func (e *Emitter) Emit(ctx context.Context, ev Event) {
	if e == nil {
		return
	}
	defer func() { _ = recover() }()
	if ctx == nil {
		ctx = context.Background()
	}
	if !Valid(ev.Name, ev.Reason) {
		ev.Reason = Other
	}
	now := time.Now
	if e.Now != nil {
		now = e.Now
	}
	ev.At = now().UTC().Truncate(time.Millisecond)
	if e.Count != nil {
		e.Count(ctx, string(ev.Name), string(ev.Reason))
	}
	if e.Observe != nil {
		e.observe(e.Observe, ev)
	}
	e.mu.RLock()
	extra := e.extra
	e.mu.RUnlock()
	for _, f := range extra {
		e.observe(f, ev)
	}
	if e.mem != nil {
		e.mem.add(ev)
	}
	if e.Log == nil {
		return
	}
	r := slog.NewRecord(ev.At, slog.LevelInfo, "event "+string(ev.Name), 0)
	r.AddAttrs(slog.Int("jobvm_event", SchemaVersion),
		slog.String("event", string(ev.Name)), slog.String("reason", string(ev.Reason)))
	str := func(k, v string) {
		if v != "" {
			r.AddAttrs(slog.String(k, v))
		}
	}
	str(OriginField, e.Origin)
	str("install", e.Install)
	str("env", e.Env)
	if ev.JobID != 0 {
		r.AddAttrs(slog.String("job_id", strconv.FormatInt(ev.JobID, 10)))
	}
	if ev.RunID != 0 {
		r.AddAttrs(slog.String("run_id", strconv.FormatInt(ev.RunID, 10)))
	}
	str("repo", ev.Repo)
	str("workflow", ev.Workflow)
	str("job_name", ev.JobName)
	str("runner", ev.Runner)
	str("vm", ev.VM)
	str("zone", ev.Zone)
	str("machine_type", ev.MachineType)
	switch ev.Spot {
	case "true", "false":
		r.AddAttrs(slog.Bool("spot", ev.Spot == "true"))
	}
	str("runtime", ev.Runtime)
	if ev.Attempt != 0 {
		r.AddAttrs(slog.Int("attempt", ev.Attempt))
	}
	if ev.Duration > 0 {
		r.AddAttrs(slog.Int64("duration_ms", ev.Duration.Milliseconds()))
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()))
		if e.LogAttrs != nil {
			r.Add(dropTraceID(e.LogAttrs(ctx))...)
		}
	}
	if d := details(ev.Details); len(d) > 0 {
		r.AddAttrs(slog.Any("details", d))
	}
	_ = e.Log.Handler().Handle(ctx, r)
}

// dropTraceID removes a trace_id pair: Emit writes it already.
func dropTraceID(kv []any) []any {
	out := make([]any, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		if k, _ := kv[i].(string); k == "trace_id" {
			continue
		}
		out = append(out, kv[i], kv[i+1])
	}
	return out
}

// scalar returns v when it is a scalar detail value (a long string cut).
// ok is false for another type and for an empty string.
func scalar(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		x = textcut.Bytes(x, maxDetail)
		return x, x != ""
	case float32:
		return x, finite(float64(x))
	case float64:
		return x, finite(x)
	case bool, int, int32, int64, uint, uint32, uint64:
		return x, true
	}
	return nil, false
}

// finite tells if f is not NaN and not an infinity. JSON has no value for
// NaN or an infinity: the JSON log handler writes an error in place of
// the full details object.
func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// details keeps the scalar values of d. A long string is cut.
func details(d map[string]any) map[string]any {
	if len(d) == 0 {
		return nil
	}
	out := make(map[string]any, len(d))
	for k, v := range d {
		switch x := v.(type) {
		case string:
			x = textcut.Bytes(x, maxDetail)
			if x != "" {
				out[k] = x
			}
		case bool, int, int32, int64, uint, uint32, uint64, float32, float64:
			if sv, ok := scalar(x); ok {
				out[k] = sv
			}
		case []string:
			// At most 20 items. A long item is cut, as a string value.
			if len(x) > 0 {
				s := make([]string, 0, min(len(x), 20))
				for _, it := range x[:min(len(x), 20)] {
					it = textcut.Bytes(it, maxDetail)
					s = append(s, it)
				}
				out[k] = s
			}
		case []float64:
			// A list of numbers, for example the daily spot preemption
			// rates of spot.history (the view spot_history reads them).
			// At most MaxDetailList items. Until 2026-11-27 the list was
			// dropped with no message.
			// A list with a NaN or an infinity is dropped: a JSON number
			// cannot hold it, and a changed item would move the index.
			if l := x[:min(len(x), MaxDetailList)]; len(l) > 0 && !slices.ContainsFunc(l, func(f float64) bool { return !finite(f) }) {
				out[k] = l
			}
		case []int:
			if len(x) > 0 {
				out[k] = x[:min(len(x), MaxDetailList)]
			}
		case map[string]int64:
			// A small set of named numbers, for example the phases of
			// job.timeline. At most 20 keys (the first in sort order) of
			// at most 32 bytes. Until 2026-11-27 a larger map kept 20
			// random keys.
			if len(x) > 0 {
				m := make(map[string]int64, min(len(x), 20))
				for _, mk := range slices.Sorted(maps.Keys(x)) {
					if len(m) >= 20 {
						break
					}
					if len(mk) <= 32 {
						m[mk] = x[mk]
					}
				}
				out[k] = m
			}
		case []map[string]any:
			// A list of small objects with scalar values, for example
			// the steps of job.steps. At most MaxDetailList items.
			if len(x) > 0 {
				l := make([]map[string]any, 0, min(len(x), MaxDetailList))
				for _, it := range x[:min(len(x), MaxDetailList)] {
					m := make(map[string]any, len(it))
					for ik, iv := range it {
						if sv, ok := scalar(iv); ok && len(ik) <= 32 {
							m[ik] = sv
						}
					}
					l = append(l, m)
				}
				out[k] = l
			}
		case map[string]int:
			// Named counts. At most MaxDetailMap keys (the first in sort
			// order) of at most 32 bytes.
			if len(x) > 0 {
				m := make(map[string]int, min(len(x), MaxDetailMap))
				for _, mk := range slices.Sorted(maps.Keys(x)) {
					if len(m) >= MaxDetailMap {
						break
					}
					if len(mk) <= 32 {
						m[mk] = x[mk]
					}
				}
				out[k] = m
			}
		case map[string]any:
			// A small object with scalar values, for example the carbon
			// estimate of job.timeline. At most MaxDetailMap keys (the
			// first in sort order) of at most 32 bytes; a value that is
			// not a scalar is dropped. Until 2026-11-27 the whole object
			// was dropped with no message.
			if len(x) > 0 {
				m := make(map[string]any, min(len(x), MaxDetailMap))
				for _, mk := range slices.Sorted(maps.Keys(x)) {
					if len(m) >= MaxDetailMap {
						break
					}
					if sv, ok := scalar(x[mk]); ok && len(mk) <= 32 {
						m[mk] = sv
					}
				}
				if len(m) > 0 {
					out[k] = m
				}
			}
		case json.RawMessage:
			// A checked object (MaxDetailJSON). Other struct values are
			// dropped: the log line has no field of them.
			if len(x) > 0 && len(x) <= MaxDetailJSON && json.Valid(x) {
				out[k] = x
			}
		case map[string]string:
			// Named strings, for example the setting values of
			// config.change. At most MaxDetailMap keys (the first in
			// sort order) of at most 64 bytes.
			if len(x) > 0 {
				m := make(map[string]string, min(len(x), MaxDetailMap))
				for _, mk := range slices.Sorted(maps.Keys(x)) {
					if len(m) >= MaxDetailMap {
						break
					}
					if v := x[mk]; len(mk) <= 64 {
						v = textcut.Bytes(v, maxDetail)
						m[mk] = v
					}
				}
				out[k] = m
			}
		}
	}
	return out
}

// Dropped returns the keys of d with a value that the log line does not
// get: a type that details does not keep, for example a time.Duration, a
// []int or a struct. A nested key is "key.sub" (map[string]any) or
// "key[].sub" ([]map[string]any). An empty value is not in the list: the
// writer drops it on purpose. The limits on counts and lengths are not
// checked. Tests use it: Event.Details in a test can have a field that
// BigQuery never gets (2026-11-27: map[string]any was dropped silently).
func Dropped(d map[string]any) []string {
	var out []string
	kept := details(d)
	for _, k := range slices.Sorted(maps.Keys(d)) {
		v := d[k]
		if empty(v) {
			continue
		}
		if _, ok := kept[k]; !ok {
			out = append(out, k)
			continue
		}
		switch x := v.(type) {
		case map[string]any:
			for _, sk := range slices.Sorted(maps.Keys(x)) {
				if _, ok := scalar(x[sk]); !ok && !empty(x[sk]) {
					out = append(out, k+"."+sk)
				}
			}
		case []map[string]any:
			seen := map[string]bool{}
			for _, it := range x {
				for _, ik := range slices.Sorted(maps.Keys(it)) {
					if _, ok := scalar(it[ik]); !ok && !empty(it[ik]) && !seen[ik] {
						seen[ik] = true
						out = append(out, k+"[]."+ik)
					}
				}
			}
		}
	}
	return out
}

// empty tells if v is nil, a nil pointer, or a string, slice or map of
// length 0.
func empty(v any) bool {
	if v == nil {
		return true
	}
	r := reflect.ValueOf(v)
	switch r.Kind() {
	case reflect.String, reflect.Slice, reflect.Map:
		return r.Len() == 0
	case reflect.Pointer, reflect.Interface:
		return r.IsNil()
	}
	return false
}

// Dropped returns "event: key" for each Details key of the recorded
// events that the log line does not get (Dropped).
func (m *Memory) Dropped() []string {
	var out []string
	for _, ev := range m.Events() {
		for _, k := range Dropped(ev.Details) {
			out = append(out, string(ev.Name)+": "+k)
		}
	}
	return out
}

// TB is the part of testing.TB that FailOnDropped uses.
type TB interface {
	Helper()
	Cleanup(func())
	Errorf(format string, args ...any)
}

// FailOnDropped makes the test fail at its end when a recorded event has
// a Details field that the log line, and so BigQuery, does not get.
func (m *Memory) FailOnDropped(t TB) {
	t.Helper()
	t.Cleanup(func() {
		if d := m.Dropped(); len(d) > 0 {
			t.Errorf("event fields that the log line does not get (events.Dropped): %v", d)
		}
	})
}

// Memory keeps the events of an Emitter in memory (tests).
type Memory struct {
	mu  sync.Mutex
	evs []Event
}

// NewMemory returns an Emitter that keeps its events in memory and
// writes no log line.
func NewMemory() (*Emitter, *Memory) {
	m := &Memory{}
	return &Emitter{mem: m}, m
}

func (m *Memory) add(ev Event) {
	m.mu.Lock()
	m.evs = append(m.evs, ev)
	m.mu.Unlock()
}

// Events returns a copy of the events.
func (m *Memory) Events() []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Event(nil), m.evs...)
}

// Find returns the events with this name.
func (m *Memory) Find(n Name) []Event {
	var out []Event
	for _, ev := range m.Events() {
		if ev.Name == n {
			out = append(out, ev)
		}
	}
	return out
}

// Has tells if an event with this name and reason exists.
func (m *Memory) Has(n Name, r Reason) bool {
	for _, ev := range m.Find(n) {
		if ev.Reason == r {
			return true
		}
	}
	return false
}

// Reasons returns the reasons of the events with this name, in order.
func (m *Memory) Reasons(n Name) []Reason {
	var out []Reason
	for _, ev := range m.Find(n) {
		out = append(out, ev.Reason)
	}
	return out
}
