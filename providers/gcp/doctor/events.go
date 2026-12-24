// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The decision events of the controller in Cloud Logging (docs/events.md).
// "jobvm events" and the console page Events read them. The calls are
// read-only (entries:list).

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/progress"
)

// EventFilter is the Cloud Logging filter for the events of an install
// since a time, with the origin of the install (eventorigin.go). event, when it is not empty, selects one event name, or
// several names with a comma between them (one read for several small
// event names: each entries:list call takes 1.5 to 7 s).
func EventFilter(o Origin, install string, since time.Time, event string) string {
	return EventRangeFilter(o, install, since, time.Time{}, event)
}

// EventRangeFilter is EventFilter with an end time: the events from
// since to until, both included. A zero until has no end.
func EventRangeFilter(o Origin, install string, since, until time.Time, event string) string {
	if install == "" {
		install = "jobvm"
	}
	f := fmt.Sprintf(`resource.type="cloud_run_revision" AND jsonPayload.jobvm_event>=1 AND jsonPayload.install=%q AND timestamp>=%q`,
		install, since.UTC().Format(time.RFC3339)) + o.Clause()
	if !until.IsZero() {
		f += fmt.Sprintf(` AND timestamp<=%q`, until.UTC().Format(time.RFC3339Nano))
	}
	if names := strings.Split(event, ","); len(names) > 1 {
		var qs []string
		for _, n := range names {
			qs = append(qs, fmt.Sprintf("%q", n))
		}
		f += ` AND jsonPayload.event=(` + strings.Join(qs, " OR ") + `)`
	} else if event != "" {
		f += fmt.Sprintf(` AND jsonPayload.event=%q`, event)
	}
	return f
}

// JobFilter is the Cloud Logging filter for the events of one job ID of
// an install since a time.
func JobFilter(o Origin, install string, since time.Time, jobID string) string {
	return EventFilter(o, install, since, "") + fmt.Sprintf(` AND jsonPayload.job_id=%q`, jobID)
}

// ReadEventsEach reads the events of an install from since to until
// (both included; a zero until has no end), newest first (at most max),
// one page of pageSize lines at a time, and calls fn for each event. The
// memory holds one page of raw lines only. event, when it is not empty,
// selects one event name.
func ReadEventsEach(ctx context.Context, api API, o Origin, project, install string, since, until time.Time, event string, max, pageSize int, fn func(events.Record) error) error {
	ctx, _ = progress.Reading(ctx, "reads job events")
	err := ReadLogsEach(ctx, api, project, EventRangeFilter(o, install, since, until, event), max, pageSize, func(es []LogEntry) error {
		for i := range es {
			if r, ok := events.FromFields(es[i].Timestamp, es[i].JSONPayload); ok {
				if err := fn(r); err != nil {
					return err
				}
			}
			es[i] = LogEntry{} // the raw line can go after fn
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("read events from Cloud Logging: %w", err)
	}
	return nil
}

// ReadJobEvents returns the events of one job ID of an install since a
// time, newest first (at most max).
func ReadJobEvents(ctx context.Context, api API, o Origin, project, install string, since time.Time, jobID string, max int) ([]events.Record, error) {
	es, err := ReadLogs(ctx, api, project, JobFilter(o, install, since, jobID), max)
	if err != nil {
		return nil, fmt.Errorf("read events from Cloud Logging: %w", err)
	}
	out := make([]events.Record, 0, len(es))
	for _, e := range es {
		if r, ok := events.FromFields(e.Timestamp, e.JSONPayload); ok {
			r.Unchecked = !o.Proved(e) // no value: an older controller, or a VM
			out = append(out, r)
		}
	}
	return out, nil
}

// ReadEvents returns the events of an install since a time, newest first
// (at most max). keep names the details of the events; none: all details.
// A caller of job.timeline events names them: 70 % of such an event is the
// job profile.
func ReadEvents(ctx context.Context, api API, o Origin, project, install string, since time.Time, event string, max int, keep ...string) ([]events.Record, error) {
	return ReadRepoEvents(ctx, api, o, project, install, since, event, nil, false, max, keep...)
}

// RepoClause selects the events of the repositories, or "" for no
// repository. Cloud Logging compares a text with no case, and the full
// text (measured on 2026-12-22). andNoRepo also selects the events that
// have no repository, for example image.warm.
func RepoClause(repos []string, andNoRepo bool) string {
	if len(repos) == 0 {
		return ""
	}
	qs := make([]string, len(repos))
	for i, r := range repos {
		qs[i] = fmt.Sprintf("%q", r)
	}
	q := "jsonPayload.repo=(" + strings.Join(qs, " OR ") + ")"
	if andNoRepo {
		q = "(" + q + " OR NOT jsonPayload.repo:*)"
	}
	return " AND " + q
}

// ReadRepoEvents is ReadEvents for the events of the repositories only.
// With no repository, it reads all events.
func ReadRepoEvents(ctx context.Context, api API, o Origin, project, install string, since time.Time, event string, repos []string, andNoRepo bool, max int, keep ...string) ([]events.Record, error) {
	out := []events.Record{}
	err := readTogether(ctx, api, project, EventFilter(o, install, since, event)+RepoClause(repos, andNoRepo), since, max, keep, func(r events.Record) error {
		out = append(out, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
