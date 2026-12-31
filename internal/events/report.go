// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// Record is one event as a reader (jobvm events, the console) gets it
// back from the log store.
type Record struct {
	Time     time.Time      `json:"time"`
	Event    string         `json:"event"`
	Reason   string         `json:"reason"`
	JobID    string         `json:"job_id,omitempty"`
	RunID    string         `json:"run_id,omitempty"`
	Repo     string         `json:"repo,omitempty"`
	Workflow string         `json:"workflow,omitempty"`
	JobName  string         `json:"job_name,omitempty"`
	Runner   string         `json:"runner,omitempty"`
	VM       string         `json:"vm,omitempty"`
	Zone     string         `json:"zone,omitempty"`
	Machine  string         `json:"machine_type,omitempty"`
	Spot     string         `json:"spot,omitempty"` // "true", "false" or "" (unknown)
	Runtime  string         `json:"runtime,omitempty"`
	Attempt  int            `json:"attempt,omitempty"`
	Duration int64          `json:"duration_ms,omitempty"`
	TraceID  string         `json:"trace_id,omitempty"`
	Details  map[string]any `json:"details,omitempty"`
	// Unchecked: the reader did not check who wrote the line (Why.Unchecked).
	Unchecked bool `json:"-"`
}

// DetailRefused is the detail of the events of a refused job: a job of a public
// repository that the guard refused (for example of a fork pull request), and
// that never had a VM. The controller sets it at the end of the job.
const DetailRefused = "refused"

// Refused tells that the event is of a refused job (DetailRefused). An outsider
// can make very many of them, so the console counts them and does not list them.
func (r Record) Refused() bool { return r.Details[DetailRefused] == true }

// RecordOf is the Record of an event that Emit writes at a time, with the
// same limits. The values of Details have the types that JSON gives.
func RecordOf(at time.Time, ev Event) Record {
	r := Record{Time: at.UTC(), Event: string(ev.Name), Reason: string(ev.Reason), Repo: ev.Repo, Workflow: ev.Workflow, JobName: ev.JobName}
	if ev.JobID != 0 {
		r.JobID = strconv.FormatInt(ev.JobID, 10)
	}
	if ev.RunID != 0 {
		r.RunID = strconv.FormatInt(ev.RunID, 10)
	}
	if b, err := json.Marshal(details(ev.Details)); err == nil {
		_ = json.Unmarshal(b, &r.Details)
	}
	return r
}

// FromFields reads a Record from the JSON fields of a log line. ok is
// false when the line is not a decision event.
func FromFields(at time.Time, f map[string]any) (Record, bool) {
	if v, ok := f["jobvm_event"].(float64); !ok || !(v >= 1) {
		return Record{}, false
	}
	s := func(k string) string {
		switch v := f[k].(type) {
		case string:
			return v
		case float64:
			return fmt.Sprint(int64(v))
		}
		return ""
	}
	n := func(k string) int64 {
		v, _ := f[k].(float64)
		return int64(v)
	}
	r := Record{Time: at, Event: s("event"), Reason: s("reason"), JobID: s("job_id"), RunID: s("run_id"), Repo: s("repo"),
		Workflow: s("workflow"), JobName: s("job_name"), Runner: s("runner"), VM: s("vm"), Zone: s("zone"), Machine: s("machine_type"), Runtime: s("runtime"),
		Attempt: int(n("attempt")), Duration: n("duration_ms"), TraceID: s("trace_id")}
	if b, ok := f["spot"].(bool); ok {
		r.Spot = fmt.Sprint(b)
	}
	if d, ok := f["details"].(map[string]any); ok {
		r.Details = d
	}
	if r.Event == "" {
		return Record{}, false
	}
	return r, true
}

// Count is the number of events with one name and reason.
type Count struct {
	Event  string `json:"event"`
	Reason string `json:"reason"`
	N      int    `json:"count"`
}

// Summarize counts the records per event and reason. The result is in
// the order of the catalog, then by name; the reasons by count, most first.
func Summarize(rs []Record) []Count {
	m := map[[2]string]int{}
	for _, r := range rs {
		m[[2]string{r.Event, r.Reason}]++
	}
	order := map[string]int{}
	for i, s := range Catalog {
		order[string(s.Name)] = i
	}
	pos := func(n string) int {
		if i, ok := order[n]; ok {
			return i
		}
		return len(Catalog)
	}
	out := make([]Count, 0, len(m))
	for k, n := range m {
		out = append(out, Count{Event: k[0], Reason: k[1], N: n})
	}
	slices.SortFunc(out, func(a, b Count) int {
		return cmp.Or(cmp.Compare(pos(a.Event), pos(b.Event)), cmp.Compare(a.Event, b.Event),
			cmp.Compare(b.N, a.N), cmp.Compare(a.Reason, b.Reason))
	})
	return out
}

// Known tells if n is an event name of the catalog.
func Known(n string) bool {
	_, ok := valid[Name(n)]
	return ok
}
