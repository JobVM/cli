// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The search of "jobvm logs JOB" for the log lines of a job.
//
// Cloud Logging has no index for the job ID or the VM name: a search of 7 days
// took 6 s, and a search of some hours 1 s (2026-12-25). So the full search and
// two short searches run at the same time: the last hours, and the time of the
// job when the console knows it. A short answer counts only when it has the
// proof that no older line is missing. Else the full search is the answer.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

const (
	// jobRecent is the time of the first short search.
	jobRecent = 6 * time.Hour
	// jobLinesAfter is the time after the end of a job that the search with the
	// times of the console reads, as the job page of the console does. The last
	// usual line, job.project_records, comes in this time.
	jobLinesAfter = 7 * time.Hour
	// vmBeforeJob is the time before a job in which its VM can start: the
	// longest life of a VM (max-hours).
	vmBeforeJob = 24 * time.Hour
	// consoleTimesLimit is the longest wait for the console.
	consoleTimesLimit = 15 * time.Second
	// slowReadsAfter is the wait for the console before the slow reads start. It
	// usually answers in 1 to 2 s.
	slowReadsAfter = 1500 * time.Millisecond
)

// logWindow is a time of Cloud Logging. The zero to: no end.
type logWindow struct{ from, to time.Time }

// clause is the end of a Cloud Logging filter.
func (w logWindow) clause() string {
	s := fmt.Sprintf(` AND timestamp>=%q`, w.from.UTC().Format(time.RFC3339))
	if !w.to.IsZero() {
		s += fmt.Sprintf(` AND timestamp<%q`, w.to.UTC().Format(time.RFC3339))
	}
	return s
}

// text tells which part of the period since the read of a VM log has.
func (w logWindow) text(from time.Time, since time.Duration) string {
	switch {
	case !w.to.IsZero():
		return "the time of the job, to 7 hours after its end"
	case w.from.After(from):
		return "from 24 hours before the job to now"
	}
	return "last " + core.Short(since)
}

// jobSearch finds the controller lines of one job, newest first.
type jobSearch struct {
	since, now time.Time
	read       func(context.Context, logWindow) ([]gcpdoctor.LogEntry, error)
	// span finds the proved start and end of the job in its lines (jobSpan).
	span func([]gcpdoctor.LogEntry) (start, end time.Time)
	// whole tells that the lines from a time have the start of the job.
	whole func(es []gcpdoctor.LogEntry, from time.Time) bool
	// times asks the console for a time with the job in it. nil: the job has no
	// ID, so only the full search runs.
	times func(context.Context) (logWindow, bool)
	// slow runs one time when the short searches do not find the job.
	slow func()
}

// find returns the lines. An error of a short search or of the console is not
// an error of the command: the full search then has the answer or the error.
func (s jobSearch) find(ctx context.Context) ([]gcpdoctor.LogEntry, error) {
	type answer struct {
		es          []gcpdoctor.LogEntry
		err         error
		whole, full bool
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() { cancel(); wg.Wait() }()
	ch := make(chan answer, 3)
	wg.Go(func() {
		es, err := s.read(ctx, logWindow{from: s.since})
		ch <- answer{es: es, err: err, whole: err == nil, full: true}
	})
	slow := sync.OnceFunc(func() {
		if ctx.Err() == nil {
			s.slow()
		}
	})
	n, recent := 1, logWindow{from: s.now.Add(-jobRecent)}
	if s.times == nil || !recent.from.After(s.since) {
		slow()
	} else {
		n = 3
		known := make(chan struct{}) // the console knows the job
		wg.Go(func() {
			es, err := s.read(ctx, recent)
			a := answer{es: es, whole: err == nil && s.whole(es, recent.from)}
			ch <- a
			if a.whole {
				return
			}
			if len(es) > 0 { // a job of now with no proof, for example of an older controller
				slow()
				return
			}
			select {
			case <-known:
			case <-ctx.Done():
			case <-time.After(slowReadsAfter):
				slow()
			}
		})
		wg.Go(func() {
			w, ok := s.times(ctx)
			if !ok || w.from.Before(s.since) || w.from.After(recent.from) {
				ch <- answer{} // the other searches have this time
				return
			}
			close(known)
			if !w.to.Before(s.now) {
				w.to = time.Time{}
			}
			a := answer{}
			if es, err := s.read(ctx, w); err == nil {
				_, end := s.span(es)
				a = answer{es: es, whole: s.whole(es, w.from) && !end.IsZero()}
			}
			if ch <- a; !a.whole {
				slow()
			}
		})
	}
	var err error
	for range n {
		a := <-ch
		if a.whole {
			return a.es, nil
		}
		if a.full {
			err = a.err
		}
	}
	return nil, err
}

// jobSpan returns the time of the events that prove the start and the end of a
// job. Zero: not in es. A line that a VM can write proves nothing. A job can start
// again after its end, when GitHub sends an old webhook again: it then has no end.
func jobSpan(o gcpdoctor.Origin, es []gcpdoctor.LogEntry, jobID string) (start, end time.Time) {
	again := false
	for _, r := range gcpdoctor.LineRecords(o, es) { // the newest first
		if r.JobID != jobID {
			continue
		}
		switch r.Event {
		case string(events.WebhookReceived):
			again = again || r.Reason == string(events.Queued)
		case string(events.LaunchDone), string(events.RunnerStarted):
			again = true
		}
		switch {
		case r.Unchecked:
		case r.Event == string(events.WebhookReceived) && r.Reason == string(events.Queued):
			start = r.Time // the oldest: es has the newest line first
		case r.Event == string(events.JobTimeline) && end.IsZero() && !again:
			end = r.Time
		}
	}
	return start, end
}

// jobWhole is gcpdoctor.JobWhole for the lines of a job.
func jobWhole(o gcpdoctor.Origin, es []gcpdoctor.LogEntry, jobID string, from time.Time) bool {
	return gcpdoctor.JobWhole(slices.DeleteFunc(gcpdoctor.LineRecords(o, es), func(r events.Record) bool { return r.JobID != jobID }), from)
}

// madeAt is a time before the job was made, or zero when the lines do not prove
// it. A VM with the name of the job is not older.
func madeAt(whole func([]gcpdoctor.LogEntry, time.Time) bool, es []gcpdoctor.LogEntry, start time.Time) time.Time {
	from := start.Add(-30 * time.Minute)
	if start.IsZero() || !whole(es, from) {
		return time.Time{}
	}
	return from
}

// vmWindow is the time of the log of the VM of a job with these times.
func vmWindow(start, end, since, now time.Time) logWindow {
	w := logWindow{from: since}
	if start.IsZero() {
		return w
	}
	if t := start.Add(-vmBeforeJob); t.After(since) {
		w.from = t
	}
	if t := end.Add(jobLinesAfter); !end.IsZero() && t.Before(now) {
		w.to = t
	}
	return w
}

// covers tells that a read of the VM log of the time w has all lines of a job
// with these times.
func (w logWindow) covers(start, end, since time.Time) bool {
	return !start.IsZero() && !w.from.After(vmWindow(start, end, since, time.Time{}).from) &&
		(w.to.IsZero() || !end.IsZero() && !w.to.Before(end.Add(jobLinesAfter-time.Minute)))
}

// vmReads are the reads of the VMs of one "jobvm logs". They can start before it
// is known which VM ran the job.
type vmReads struct {
	ctx   context.Context
	api   gcpdoctor.API
	c     common
	mu    sync.Mutex
	zones map[string]*later[string]
	early map[string]*vmLog
	ends  []func()
}

// vmLog is the read of the log of one VM.
type vmLog struct {
	*later[[]gcpdoctor.LogEntry]
	window logWindow
}

// zone is the read of the zone of a VM: one for each VM.
func (r *vmReads) zone(vm string) *later[string] {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.zones[vm] == nil {
		l := newLater(r.ctx, func(ctx context.Context) (string, error) {
			return gcpdoctor.FindVM(ctx, r.api, r.c.project, r.c.region, vm)
		})
		r.zones[vm], r.ends = l, append(r.ends, l.end)
	}
	return r.zones[vm]
}

func (r *vmReads) log(vm string, w logWindow) *vmLog {
	l := newLater(r.ctx, func(ctx context.Context) ([]gcpdoctor.LogEntry, error) {
		return gcpdoctor.ReadLogs(ctx, r.api, r.c.project, fmt.Sprintf(`resource.type="gce_instance" AND labels.instance_name=%q`, vm)+w.clause(), 2000)
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ends = append(r.ends, l.end)
	return &vmLog{l, w}
}

// ahead starts the read of the log of a VM for logOf.
func (r *vmReads) ahead(vm string, w logWindow) {
	l := r.log(vm, w)
	l.run()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.early[vm] = l
}

// logOf is the read of the log of the VM of a job with these times.
func (r *vmReads) logOf(vm string, start, end, since, now time.Time) *vmLog {
	r.mu.Lock()
	l := r.early[vm]
	r.mu.Unlock()
	if l != nil && l.window.covers(start, end, since) {
		return l
	}
	return r.log(vm, vmWindow(start, end, since, now))
}

// end stops all reads and waits for them.
func (r *vmReads) end() {
	for _, end := range r.ends {
		end()
	}
}

// consoleJobTimes asks the console when a job ran and on which VM. ok is false
// when the console is off, does not answer or does not know the end of the job.
func consoleJobTimes(ctx context.Context, api gcpdoctor.API, c common, jobID string) (w logWindow, vm string, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, consoleTimesLimit)
	defer cancel()
	a, err := consoleTarget(ctx, c, "", func() (gcpdoctor.API, error) { return api, nil })
	if err != nil {
		return w, "", false
	}
	q, err := consoleapi.JobSpec.Parse(map[string][]string{"id": {jobID}})
	if err != nil {
		return w, "", false
	}
	env, err := a.feature(ctx, consoleapi.JobSpec, q, "cli")
	if err != nil {
		return w, "", false
	}
	var j consoleapi.Job
	if json.Unmarshal(env.Data, &j) != nil {
		return w, "", false
	}
	if w, ok = timesOfJob(j); ok {
		for _, f := range j.Machine {
			if f.Name == "VM" && runnerRE.MatchString(f.Value) {
				vm = f.Value
			}
		}
	}
	return w, vm, ok
}

// timesOfJob is the time of the lines of a job of the console. The start is an
// estimate: the search proves it.
func timesOfJob(j consoleapi.Job) (w logWindow, ok bool) {
	end, err := time.Parse("2006-01-02 15:04:05", strings.TrimSuffix(j.Ended, " UTC"))
	if err != nil {
		return w, false
	}
	ms := j.RunMS
	for _, p := range j.Phases {
		if p.Phase != "job" && p.Phase != "vm_delete" {
			ms += p.MS
		}
	}
	return logWindow{end.Add(-time.Duration(ms)*time.Millisecond - 30*time.Minute), end.Add(jobLinesAfter)}, true
}

// later is a read that starts only when run or get needs it.
type later[T any] struct {
	once sync.Once
	done chan struct{}
	stop context.CancelFunc
	read func() (T, error)
	v    T
	err  error
}

func newLater[T any](ctx context.Context, read func(context.Context) (T, error)) *later[T] {
	ctx, stop := context.WithCancel(ctx)
	return &later[T]{done: make(chan struct{}), stop: stop, read: func() (T, error) { return read(ctx) }}
}

func (l *later[T]) run() {
	l.once.Do(func() {
		go func() {
			defer close(l.done)
			l.v, l.err = l.read()
		}()
	})
}

func (l *later[T]) get() (T, error) {
	l.run()
	<-l.done
	return l.v, l.err
}

// end stops the read, and waits for it when it runs.
func (l *later[T]) end() {
	l.stop()
	l.once.Do(func() { close(l.done) })
	<-l.done
}
