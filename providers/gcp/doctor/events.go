// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The decision events of the controller in Cloud Logging (docs/events.md).
// "jobvm events" and the console page Events read them. The calls are
// read-only (entries:list).

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/reqwork"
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
	return ReadRepoEventsEach(ctx, api, o, project, install, since, until, event, "", max, pageSize, fn)
}

// ReadRepoEventsEach is ReadEventsEach for one repository. repo "": all events.
func ReadRepoEventsEach(ctx context.Context, api API, o Origin, project, install string, since, until time.Time, event, repo string, max, pageSize int, fn func(events.Record) error) error {
	ctx, _ = progress.Reading(ctx, "reads job events")
	filter := EventRangeFilter(o, install, since, until, event)
	if repo != "" {
		filter += RepoClause([]string{repo}, false)
	}
	err := ReadLogsEach(ctx, api, project, filter, max, pageSize, func(es []LogEntry) error {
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

// jobAges are the borders between the parts of the read of one job.
var jobAges = []time.Duration{24 * time.Hour, 2 * 24 * time.Hour, 4 * 24 * time.Hour, 8 * 24 * time.Hour}

// jobStartMargin: an event of a job can come a short time before the event
// that GitHub queued it.
const jobStartMargin = 10 * time.Minute

// ReadJobEvents returns the events of one job ID of an install since a
// time, newest first (at most max).
//
// Cloud Logging has no index for the job ID: a search of 14 days took 9 to
// 12 s, and a search of the last day 2 s (2026-12-24). So the read has parts
// (jobAges) that run at the same time. It stops at the part with the start
// of the job: the older parts have no event of it.
func ReadJobEvents(ctx context.Context, api API, o Origin, project, install string, since time.Time, jobID string, max int) ([]events.Record, error) {
	ctx, cancel := context.WithCancel(core.WithQuotaWait(ctx, nil))
	defer cancel()
	type part struct {
		from time.Time
		rs   []events.Record
		err  error
		done chan struct{}
	}
	var parts []*part
	now, until := time.Now(), time.Time{}
	for i := 0; ; i++ {
		p := &part{from: since, done: make(chan struct{})}
		if i < len(jobAges) {
			if t := now.Add(-jobAges[i]).Truncate(time.Second); t.After(since) {
				p.from = t
			}
		}
		filter := JobFilter(o, install, p.from, jobID)
		if !until.IsZero() {
			filter += fmt.Sprintf(` AND timestamp<%q`, until.UTC().Format(time.RFC3339))
		}
		go func() {
			defer close(p.done)
			p.rs, p.err = readJobPart(ctx, api, o, project, filter, max)
		}()
		parts, until = append(parts, p), p.from
		if p.from.Equal(since) {
			break
		}
	}
	out := []events.Record{}
	for _, p := range parts {
		<-p.done
		if p.err != nil {
			return nil, fmt.Errorf("read events from Cloud Logging: %w", p.err)
		}
		out = append(out, p.rs...)
		if len(out) >= max {
			return out[:max], nil
		}
		if JobWhole(out, p.from) {
			break
		}
	}
	return out, nil
}

// readJobPart reads the events of one job with a filter, newest first.
func readJobPart(ctx context.Context, api API, o Origin, project, filter string, max int) (rs []events.Record, err error) {
	err = reqwork.Catch("the read of the events of a job", func() error {
		es, err := ReadLogs(ctx, api, project, filter, max)
		for _, e := range es {
			if r, ok := events.FromFields(e.Timestamp, e.JSONPayload); ok {
				r.Unchecked = !o.Proved(e) // no value: an older controller, or a VM
				rs = append(rs, r)
			}
		}
		return err
	})
	return rs, err
}

// JobWhole tells that rs, the events of one job from a time, has the start of the
// job: no older line has an event of it.
//
// A webhook "queued" alone is no proof: GitHub can send an old one again, and the
// job can then get a second VM. So an event must also tell when GitHub made the
// job (details.since_queued_ms): launch.done, and webhook.received of a newer
// controller. An event that tells an older time is the proof of the opposite.
func JobWhole(rs []events.Record, from time.Time) bool {
	in := func(t time.Time) bool { return t.Sub(from) > jobStartMargin }
	start, made := false, false
	for _, r := range rs {
		if r.Unchecked {
			continue
		}
		if ms, ok := r.Details["since_queued_ms"].(float64); ok {
			if made = in(r.Time.Add(-time.Duration(ms) * time.Millisecond)); !made {
				return false
			}
		}
		start = start || r.Event == string(events.WebhookReceived) && r.Reason == string(events.Queued) && in(r.Time)
	}
	return start && made
}

const (
	// jobSpanBefore is the time before the start of a job in ReadJobSpan.
	jobSpanBefore = jobStartMargin + 5*time.Minute
	// jobSpanAfter is the time after the end of a job. Its last events come at
	// the delete of its VM: at most 21 minutes after the end for 461 jobs
	// (2026-12-25).
	jobSpanAfter = time.Hour
	// jobRecordsAfter is the time after the end of a job for the event
	// job.project_records. The hourly read of the metrics writes it. The read goes
	// back at most 6 hours (projectrecords.MaxWindow), and it ends 10 minutes
	// before the present time. An action in the console can come at any time after
	// the end. A read with no limit took 1.7 to 5 s for a job of 2 to 14 days
	// (2026-12-25), so an action after this time is not in the answer.
	jobRecordsAfter = 7 * time.Hour
)

// jobLateEvents are the events that come later than jobSpanAfter.
var jobLateEvents = strings.Join([]string{string(events.JobProjectRecords), string(events.ConsoleRerun), string(events.ConsoleDenied)}, ",")

// ReadJobSpan is ReadJobEvents for a job with a known start and end (zero: it
// runs). It searches only the logs of that time, so it is much faster: 0.8 s
// and not 2.8 s for a job of the last day (2026-12-25).
//
// whole is false when the read does not have the start of the job, or has max
// events. The caller then uses ReadJobEvents. It does the same when the answer
// has no end record of a job with a known end: end can be too early.
func ReadJobSpan(ctx context.Context, api API, o Origin, project, install string, start, end time.Time, jobID string, max int) (rs []events.Record, whole bool, err error) {
	ctx = core.WithQuotaWait(ctx, nil)
	from := start.Add(-jobSpanBefore)
	filter := JobFilter(o, install, from, jobID)
	late := func() ([]events.Record, error) { return nil, nil }
	if to := end.Add(jobSpanAfter); !end.IsZero() && to.Before(time.Now()) {
		border := to.UTC().Format(time.RFC3339)
		filter += fmt.Sprintf(` AND timestamp<%q`, border)
		var lateRs []events.Record
		var lateErr error
		done := make(chan struct{})
		go func() {
			defer close(done)
			lateRs, lateErr = readJobPart(ctx, api, o, project, EventFilter(o, install, to, jobLateEvents)+
				fmt.Sprintf(` AND jsonPayload.job_id=%q AND timestamp<%q`, jobID, end.Add(jobRecordsAfter).UTC().Format(time.RFC3339)), max)
		}()
		late = func() ([]events.Record, error) { <-done; return lateRs, lateErr }
	}
	rs, err = readJobPart(ctx, api, o, project, filter, max)
	last, lateErr := late()
	if err = cmp.Or(err, lateErr); err != nil {
		return nil, false, fmt.Errorf("read events from Cloud Logging: %w", err)
	}
	rs = append(last, rs...)
	return rs, len(rs) < max && JobWhole(rs, from), nil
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
	err := readTogether(ctx, api, project, EventFilter(o, install, since, event)+RepoClause(repos, andNoRepo), since, max, keep, "reads job events", eventLineParser(func(r events.Record) error {
		out = append(out, r)
		return nil
	}))
	if err != nil {
		return nil, fmt.Errorf("read events from Cloud Logging: %w", err)
	}
	return out, nil
}
