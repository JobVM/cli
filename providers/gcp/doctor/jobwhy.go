// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The reason of a job that waits: "jobvm logs" and the doctor stage
// first-job read the controller lines of the job and explain them
// (events.Explain).

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/events"
)

const (
	// jobWhyMax limits the jobs of one JobWhys read, and jobWhyLines its
	// log lines.
	jobWhyMax   = 10
	jobWhyLines = 1000
)

// ServiceClause selects the log lines of the Cloud Run services of one
// install. Two installs can share a project, and both can write a line of
// the same job: each gets the webhooks of its own App or owner. The
// listener writes the refusals and the launches of the scale set fleets.
func ServiceClause(install string) string {
	return fmt.Sprintf(`resource.labels.service_name=(%q OR %q OR %q OR %q)`, install+"-controller", install+"-tasks", install+"-console", install+"-listener")
}

// ExplainLines explains the controller lines of one job, newest first.
// It drops an event that the controller of the install o did not write:
// the text of such an event could tell the user to run a command. An
// event of another install in the project has another origin value, so it
// does not count too. With no origin (an older module, or no right to
// read the service), each event counts, and the reason is Unchecked. The
// reason is also Unchecked for an event with no value from before the
// first origin.
func ExplainLines(o Origin, es []LogEntry) (events.Why, bool) {
	rs := LineRecords(o, es)
	if w, ok := events.Explain(rs); ok {
		return w, true
	}
	// The job started: JobVM can have stopped it, or it had no memory.
	return events.ExplainEnded(rs)
}

// LineRecords makes the records of the controller lines es, in the same
// order. It drops the events that ExplainLines does not count.
func LineRecords(o Origin, es []LogEntry) []events.Record {
	rs := make([]events.Record, 0, len(es))
	for _, e := range es {
		r := lineRecord(e)
		if r.Event != "" {
			if o.Token != "" && !o.Wrote(e) {
				continue
			}
			r.Unchecked = !o.Proved(e)
		}
		rs = append(rs, r)
	}
	return rs
}

// StartedOn returns the newest runner.started event of a runner of an
// install since a time. ok is false when no job started on the runner.
func StartedOn(ctx context.Context, api API, o Origin, project, install string, since time.Time, runner string) (events.Record, bool, error) {
	f := EventFilter(o, install, since, string(events.RunnerStarted)) + fmt.Sprintf(` AND jsonPayload.runner=%q`, runner)
	es, err := ReadLogs(ctx, api, project, f, 1)
	if err != nil || len(es) == 0 {
		return events.Record{}, false, err
	}
	r, ok := events.FromFields(es[0].Timestamp, es[0].JSONPayload)
	return r, ok, nil
}

func lineRecord(e LogEntry) events.Record {
	if r, ok := events.FromFields(e.Timestamp, e.JSONPayload); ok {
		return r
	}
	s := func(k string) string { v, _ := e.JSONPayload[k].(string); return v }
	msg := s("message")
	if p := s("path"); p != "" && p != "/tasks/launch" {
		msg = "" // another task of the job, for example the cleanup
	}
	r := events.LineRecord(msg, cmp.Or(s("reason"), s("err")))
	r.Time = e.Timestamp
	return r
}

// lineJob is the job ID of a controller line: job_id of an event, or job
// of another line.
func lineJob(e LogEntry) int64 {
	for _, k := range []string{"job_id", "job"} {
		switch v := e.JSONPayload[k].(type) {
		case string:
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				return n
			}
		case float64:
			return int64(v)
		case json.Number:
			n, _ := v.Int64()
			return n
		}
	}
	return 0
}

// JobWhys reads the reason of each job of an install with one Cloud Logging call, for at
// most jobWhyMax jobs. A job with no known reason is not in the result.
func JobWhys(ctx context.Context, api API, o Origin, project, install string, since time.Time, ids []int64) (map[int64]events.Why, error) {
	ids = ids[:min(len(ids), jobWhyMax)]
	if len(ids) == 0 {
		return nil, nil
	}
	var or []string
	for _, id := range ids {
		or = append(or, fmt.Sprintf("jsonPayload.job=%d OR jsonPayload.job_id=\"%d\"", id, id))
	}
	es, err := ReadLogs(ctx, api, project, fmt.Sprintf(`resource.type="cloud_run_revision" AND %s AND (%s) AND timestamp>=%q`,
		ServiceClause(install), strings.Join(or, " OR "), since.UTC().Format(time.RFC3339)), jobWhyLines)
	if err != nil {
		return nil, fmt.Errorf("read the controller lines from Cloud Logging: %w", err)
	}
	by := map[int64][]LogEntry{}
	for _, e := range es {
		if id := lineJob(e); slices.Contains(ids, id) {
			by[id] = append(by[id], e)
		}
	}
	out := map[int64]events.Why{}
	for id, l := range by {
		if w, ok := ExplainLines(o, l); ok {
			out[id] = w
		}
	}
	return out, nil
}
