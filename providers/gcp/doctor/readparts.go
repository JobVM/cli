// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The long log reads of the CLI: a person waits for them. ReadEventsTogether
// needs three steps before most of its calls start: the Cloud Run service, its
// revisions (the origin values) and the first page. Here the first pages start
// at once, one for each part of the period, while the origin is read.

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/reqwork"
)

const (
	// readPartCount is the number of parts. A small install needs one call
	// for each part.
	readPartCount = 4
	// cliEventPages is maxEventPages for the CLI. With 16, a read of one day of
	// job.timeline lines was not faster (2026-12-25), and 16 decodes at the
	// same time can need 450 MB.
	cliEventPages = 8
	// maxSplit is the most parts for the rest of a part.
	maxSplit = 8
	// newestFirst and newestSplit are the number of parts of about one page
	// in the first step of a read of the newest lines, and the most in a step
	// (back). With their second pages, the parts of a step fit in one minute of
	// the read quota.
	newestFirst = 3
	newestSplit = 24
	newestReads = 8 // of these parts at the same time, in their order: a full quota then cuts few newer ones
)

// ReadRepoEventsFast is ReadRepoEvents for the CLI. origin can still run: the
// read does not wait for it. With an error, the result has the newest events
// without a hole. newest is for a caller that uses such a part: the read then
// goes from the newest events to the older ones, and not to all parts of the
// period at the same time.
func ReadRepoEventsFast(ctx context.Context, api API, origin func() Origin, project, install string, since time.Time, event string, repos []string, andNoRepo, newest bool, max int, keep ...string) ([]events.Record, error) {
	if newest {
		ctx = context.WithValue(ctx, newestKey{}, true)
	}
	out := []events.Record{}
	err := readParts(ctx, api, project, func(o Origin) string {
		return EventFilter(o, install, since, event) + RepoClause(repos, andNoRepo)
	}, origin, since, max, keep, "reads job events", eventLineParser(func(r events.Record) error {
		out = append(out, r)
		return nil
	}))
	if err != nil {
		return out, fmt.Errorf("read events from Cloud Logging: %w", err)
	}
	return out, nil
}

type newestKey struct{}

// readParts is readTogether with a filter for each origin. The first page of
// each part has no origin in the filter, so it does not wait for origin. The
// read then drops each line that the controller did not write (Origin.Wrote).
// All other calls have the origin in the filter: false lines, for example of
// job code, must not use the read quota or the limit max.
func readParts(ctx context.Context, api API, project string, filter func(Origin) string, origin func() Origin, since time.Time, max int, keep []string, what string, parse lineParser) error {
	ctx = core.WithQuotaWait(ctx, nil)
	lines, err := partLines(ctx, api, project, filter, origin, since, max, keep, what, parse)
	for _, l := range lines {
		if l.give != nil {
			if err := l.give(); err != nil {
				return err
			}
		}
	}
	return err
}

// partLines reads the parts of the period at the same time. It returns the
// lines, newest first. With an error, they have no hole.
func partLines(ctx context.Context, api API, project string, filter func(Origin) string, origin func() Origin, since time.Time, max int, keep []string, what string, parse lineParser) ([]eventLine, error) {
	ctx, count := progress.Reading(ctx, what)
	r := &partRead{w: windowRead{api: api, project: project, filter: filter(Origin{}), keep: keep, parse: parse, max: max, count: count}}
	r.origin = sync.OnceValues(func() (Origin, string) { o := origin(); return o, filter(o) })
	n := readPartCount
	if r.newest = ctx.Value(newestKey{}) != nil; r.newest {
		n = 1
	}
	lines, err := r.split(ctx, since.UnixNano(), time.Now().UnixNano(), n, "", nil, true)
	if len(lines) >= max {
		return lines[:max], nil
	}
	return lines, err
}

// partRead reads a period in parts. A part with more than one page divides
// the rest of its time again: the lines of a busy hour then need no long chain
// of pages, where one call waits for the other.
type partRead struct {
	w      windowRead              // only for page; its filter has no origin
	origin func() (Origin, string) // the origin and the filter with it
	newest bool                    // see ReadRepoEventsFast
	mu     sync.Mutex
	pages  []partPage
}

// partPage has the number of new lines of a page and the time of its last one.
type partPage struct {
	n    int
	last int64
}

// newer counts the lines that are newer than the time at.
func (r *partRead) newer(at int64) (n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.pages {
		if p.last > at {
			n += p.n
		}
	}
	return n
}

// split divides the time from from to to in n parts and reads them at the same
// time. end is the filter for the end of the newest part, and seen has the lines
// that can come again there. open: the first page of each part has no origin in
// the filter.
func (r *partRead) split(ctx context.Context, from, to int64, n int, end string, seen map[logKey]bool, open bool) ([]eventLine, error) {
	type part struct {
		lines []eventLine
		err   error
	}
	parts := make([]part, n)
	step := (to - from) / int64(n)
	var wg sync.WaitGroup
	slots := make(chan struct{}, n)
	if r.newest {
		slots = make(chan struct{}, newestReads)
	}
	for i := range parts { // the newest part first
		p := &parts[i]
		start, stop := to-int64(i+1)*step, to-int64(i)*step
		if i == n-1 {
			start = from
		}
		f, s := end, seen
		if i > 0 {
			f, s = timeBorder("<", stop), nil
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			p.err = reqwork.Catch("the read of a part of the log", func() (err error) {
				p.lines, err = r.read(ctx, start, stop, timeBorder(">=", start)+f, s, open)
				return err
			})
		})
	}
	wg.Wait()
	var out []eventLine
	for _, p := range parts {
		out = append(out, p.lines...)
		if p.err != nil || len(out) >= r.w.max {
			return out, p.err
		}
	}
	return out, nil
}

func timeBorder(op string, at int64) string {
	return fmt.Sprintf(" AND timestamp%s%q", op, time.Unix(0, at).UTC().Format(time.RFC3339Nano))
}

// read reads the lines from from to to. border is the filter for this time.
// open: see split.
func (r *partRead) read(ctx context.Context, from, to int64, border string, seen map[logKey]bool, open bool) ([]eventLine, error) {
	ctx = context.WithValue(ctx, eventPageKey{}, true)
	var out []eventLine
	list := pages.Guard{Most: maxLogPages}
	first, last := int64(0), int64(0)
	raw := 0
	again := maps.Clone(seen)
	for tok := ""; ; {
		// The newer parts can have all lines that the caller wants.
		left := r.w.max - r.newer(to) - len(out)
		if left <= 0 {
			return out, nil
		}
		filter := r.w.filter
		if !open {
			_, filter = r.origin()
		}
		p, err := r.w.page(ctx, filter+border, tok, left+max(0, len(again)-1), again)
		if err != nil {
			return out, err
		}
		if open {
			open = false
			if o, f := r.origin(); f != filter {
				n := len(p.Entries.lines)
				p.Entries.lines = slices.DeleteFunc(p.Entries.lines, func(l eventLine) bool {
					return !o.Wrote(LogEntry{origin: l.origin, ReceiveTime: l.received})
				})
				if p.Next != "" && (len(p.Entries.lines) < n || !manyTimes(p.keys)) {
					continue // the same page with the other filter: the token is not for it
				}
			}
		}
		if again == nil {
			again = map[logKey]bool{}
		}
		for k := range p.keys {
			if raw == 0 {
				first, last = k.at, k.at
			}
			first, last = max(first, k.at), min(last, k.at)
			raw++
			again[k] = true
		}
		if ls := p.Entries.lines; len(ls) > 0 {
			out = append(out, ls...)
			r.mu.Lock()
			r.pages = append(r.pages, partPage{n: len(ls), last: ls[len(ls)-1].key.at})
			r.mu.Unlock()
		}
		if p.Next == "" {
			return out, nil
		}
		if err := list.Next(p.Next); err != nil {
			return out, fmt.Errorf("read the log: %w", err)
		}
		if raw > 0 && last < first {
			break // else all lines have the same time: go on with the token
		}
		tok = p.Next
	}
	if last < from {
		return out, fmt.Errorf("read the log: %w: a line is older than the filter", pages.ErrIncomplete)
	}
	if first > to && strings.Contains(border, "timestamp<") {
		return out, fmt.Errorf("read the log: %w: a line is newer than the filter", pages.ErrIncomplete)
	}
	// The rest starts at the last line, included: more lines can have its time.
	maps.DeleteFunc(again, func(k logKey, _ bool) bool { return k.at != last })
	rest := last - from
	span := max(first-last, int64(time.Second)) // of a page, at the rate of this page
	ctx = bulkLogs(ctx)
	if r.newest {
		lines, err := r.back(ctx, from, last, span, raw, again)
		return append(out, lines...), err
	}
	n := min(1+rest/span, maxSplit, 1+rest/int64(time.Second))
	lines, err := r.split(ctx, from, last, int(n), timeBorder("<=", last), again, false)
	return append(out, lines...), err
}

// back reads the time from from to to for a read of the newest lines, the
// newest part first. span is the time of the last page, and page is its number
// of lines. The newest hour can have many more lines than the time before it.
// So the first step has few parts, and each step sets the time of its parts by
// the number of lines of the step before.
func (r *partRead) back(ctx context.Context, from, to, span int64, page int, seen map[logKey]bool) ([]eventLine, error) {
	var out []eventLine
	end := timeBorder("<=", to)
	for most := int64(newestFirst); ; most = min(2*most, newestSplit) {
		n, start := 1+(to-from)/span, from
		if n > most {
			n, start = most, to-most*span
		}
		lines, err := r.split(ctx, start, to, int(n), end, seen, false)
		out = append(out, lines...)
		if err != nil || start == from || r.newer(start) >= r.w.max {
			return out, err
		}
		next := float64(to-start) * float64(page) / float64(max(len(lines), 1))
		span = max(int64(min(next, float64(start-from+1))), int64(time.Second)) // few lines: one part, and its page tells more
		to, end, seen = start, timeBorder("<", start), nil
	}
}

// manyTimes tells if the lines of a page have more than one time.
func manyTimes(keys map[logKey]bool) bool {
	var at int64
	n := 0
	for k := range keys {
		if n++; n > 1 && k.at != at {
			return true
		}
		at = k.at
	}
	return false
}
