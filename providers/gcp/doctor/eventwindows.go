// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The read of many decision events (console pages, jobvm timeline, jobvm
// events, jobvm cache report). One entries:list call takes 1.5 to 7 s and
// gives at most about 220 job.timeline lines of 30 KB, so 5,000 lines one
// call after the other need more than one minute. ReadEventsTogether
// splits the period in time windows and reads some of them at the same
// time.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	// eventReaders is the most calls at the same time in the controller.
	// Each call holds one page of raw JSON (about 6.5 MB for job.timeline
	// lines), and the controller has 512 MiB.
	eventReaders = 4
	// cliEventReaders is eventReaders for the CLI, which runs on a computer
	// with more memory. A call takes about 2.6 s, and most of it is the
	// search in Cloud Logging (2026-12-24).
	cliEventReaders = 8
	// readerWindows is the most time windows for the lines that count
	// (windowAges), for each reader. Each window costs at least one call, so a
	// small number is better for the limit of 60 calls in one minute. More
	// windows than readers help when the load of the period is not even.
	readerWindows = 2
)

// ReadEventsTogether is ReadEventsEach for a long read: the events of an
// install since a time, newest first, at most max, each event one time.
// It calls fn for one event at a time, in the order of ReadEventsEach.
// keep names the details that fn gets; nil: all details. It never decodes
// the other details.
//
// With an error, fn already got the newest events without a hole: the
// caller can show them for the time from the last event until now.
func ReadEventsTogether(ctx context.Context, api API, o Origin, project, install string, since time.Time, event string, max int, keep []string, fn func(events.Record) error) error {
	if err := readTogether(ctx, api, project, EventFilter(o, install, since, event), since, max, keep, "reads job events", eventLineParser(fn)); err != nil {
		return fmt.Errorf("read events from Cloud Logging: %w", err)
	}
	return nil
}

// lineParser reads the fields of one line. It returns the call that gives
// the line to the caller, or nil for a line that does not count.
type lineParser func(at time.Time, fields map[string]any) func() error

func eventLineParser(fn func(events.Record) error) lineParser {
	return func(at time.Time, f map[string]any) func() error {
		rec, ok := events.FromFields(at, f)
		if !ok {
			return nil
		}
		return func() error { return fn(rec) }
	}
}

// readTogether is ReadEventsTogether for a filter with the start since and
// for each type of line. what is the text of the progress line.
func readTogether(ctx context.Context, api API, project, filter string, since time.Time, max int, keep []string, what string, parse lineParser) error {
	readers := eventReaders
	if a, ok := api.(*HTTPAPI); ok && a.readers > 0 {
		readers = a.readers
	}
	ctx, count := progress.Reading(ctx, what)
	ctx, cancel := context.WithCancel(core.WithQuotaWait(ctx, nil))
	r := &windowRead{api: api, project: project, filter: filter, keep: keep, parse: parse, max: max, count: count, readers: readers}
	r.cond = sync.NewCond(&r.mu)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	return r.read(ctx, &wg, since)
}

type windowRead struct {
	api             API
	project, filter string
	keep            []string
	parse           lineParser
	max             int
	readers         int             // the calls at the same time
	first           int             // the lines of the first page
	firstKeys       map[logKey]bool // its lines with the time of its last line
	count           *progress.Step

	mu   sync.Mutex
	cond *sync.Cond
	next int // the next window without a reader
	wins []*eventWindow
}

// eventWindow is one time window and its lines that fn did not get yet.
type eventWindow struct {
	filter string
	seen   map[logKey]bool // the lines of the page before
	lines  []eventLine
	n      int // the lines read so far
	done   bool
	err    error
}

func (r *windowRead) read(ctx context.Context, wg *sync.WaitGroup, since time.Time) error {
	n := 0
	give := func(ls []eventLine) error {
		for _, l := range ls {
			if n >= r.max {
				return nil
			}
			n++
			if l.give != nil {
				if err := l.give(); err != nil {
					return err
				}
			}
		}
		return nil
	}
	// The first page is one call for the whole period: a small install
	// needs no more. A page can be empty and have a next page.
	var page eventPage
	list := pages.Guard{Most: maxLogPages}
	for tok := ""; ; tok = page.Next {
		var err error
		if page, err = r.page(ctx, r.filter, tok, r.max, nil); err != nil {
			return err
		}
		if err = give(page.Entries.lines); err != nil {
			return err
		}
		if page.Next == "" || n >= r.max {
			return nil
		}
		if len(page.Entries.lines) > 0 {
			break
		}
		if err = list.Next(page.Next); err != nil {
			return fmt.Errorf("read the log: %w", err)
		}
	}
	r.first = n
	r.split(since, page)
	bulk := bulkLogs(ctx)
	for range min(r.readers, len(r.wins)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.worker(bulk)
		}()
	}
	for _, w := range r.wins {
		for done := false; !done; {
			r.mu.Lock()
			for len(w.lines) == 0 && !w.done {
				r.cond.Wait()
			}
			ls, err := w.lines, w.err
			w.lines, done = nil, w.done
			r.mu.Unlock()
			if e := give(ls); e != nil {
				return e
			}
			if n >= r.max {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// split makes the windows of the time before the last line of the first
// page, the newest first. The end of the newest window is the time of that
// line, included: more lines can have the same time, and seen removes the
// lines of the first page. Each other border belongs to the newer window
// only.
func (r *windowRead) split(since time.Time, first eventPage) {
	ls := first.Entries.lines
	end := ls[len(ls)-1].key.at
	ages := windowAges(end-since.UnixNano(), ls[0].key.at-end, int64(len(ls)), int64(r.max-r.first), int64(r.readers))
	border := func(op string, age int64) string {
		return fmt.Sprintf(" AND timestamp%s%q", op, time.Unix(0, end-age).UTC().Format(time.RFC3339Nano))
	}
	for i := range len(ages) + 1 {
		w := &eventWindow{filter: r.filter}
		if i == 0 {
			w.filter += border("<=", 0)
			r.firstKeys = map[logKey]bool{}
			for k := range first.keys {
				if k.at == end {
					r.firstKeys[k] = true
				}
			}
			w.seen = r.firstKeys
		} else {
			w.filter += border("<", ages[i-1])
		}
		if i < len(ages) { // the oldest window starts at since, as r.filter says
			w.filter += border(">=", ages[i])
		}
		r.wins = append(r.wins, w)
	}
}

// windowAges returns the borders between the windows, as nanoseconds
// before the end of the first page. rest is the time that is not read yet.
// The first page had lines in the time span, and the read needs at most
// need lines more. When the newest part of rest has enough lines at that
// rate, at most readerWindows*readers windows share this part: with windows of the same size
// over 7 days, all lines that count are in the newest window, and one call
// waits for the other. The windows of the older part get longer and longer:
// they matter only when the rate was lower before.
func windowAges(rest, span, lines, need, readers int64) []int64 {
	const second = int64(time.Second)
	if rest < 2*second {
		return nil
	}
	span = max(span, second)
	part := float64(rest) // the time with the lines that count
	if t := float64(span) / float64(lines) * float64(need); t < part {
		part = t
	}
	n := min(max(int64(part/float64(span)), readers), readerWindows*readers)
	step := max(int64(part)/n, second)
	var ages []int64
	for age := step; age < rest-second/2; age += step {
		ages = append(ages, age)
		if int64(len(ages)) >= n {
			step *= 3
		}
	}
	return ages
}

// worker reads windows, the newest first, until no window is left.
func (r *windowRead) worker(ctx context.Context) {
	for {
		r.mu.Lock()
		i := r.next
		r.next++
		r.mu.Unlock()
		if i >= len(r.wins) {
			return
		}
		err := reqwork.Catch("the read of a part of the log", func() error { return r.window(ctx, i) })
		r.mu.Lock()
		r.wins[i].done, r.wins[i].err = true, err
		r.cond.Broadcast()
		r.mu.Unlock()
	}
}

func (r *windowRead) window(ctx context.Context, i int) error {
	w := r.wins[i]
	list := pages.Guard{Most: maxLogPages}
	for tok := ""; ; {
		// When the newer windows have max lines already, fn never gets a
		// line of this window.
		left := r.max - r.first
		r.mu.Lock()
		for _, x := range r.wins[:i+1] {
			left -= x.n
		}
		r.mu.Unlock()
		if left <= 0 {
			return nil
		}
		if i == 0 && tok == "" {
			left += len(r.firstKeys) - 1 // the lines of the first page come again; page adds one
		}
		page, err := r.page(ctx, w.filter, tok, left, w.seen)
		if err != nil {
			return err
		}
		w.seen = page.keys
		if i == 0 {
			// The first page can have many lines with the time of the end of
			// this window. They can come on each page of the window, and not
			// only on the first one.
			maps.Copy(w.seen, r.firstKeys)
		}
		r.mu.Lock()
		w.lines = append(w.lines, page.Entries.lines...)
		w.n += len(page.Entries.lines)
		r.cond.Broadcast()
		r.mu.Unlock()
		if err := list.Next(page.Next); err != nil {
			return fmt.Errorf("read the log: %w", err)
		}
		if tok = page.Next; tok == "" {
			return nil
		}
	}
}

// page reads one page of at most want new lines. seen has the lines that
// can come again: Cloud Logging gives the last line of a page again as the
// first line of the next page (ReadLogsEach).
func (r *windowRead) page(ctx context.Context, filter, tok string, want int, seen map[logKey]bool) (eventPage, error) {
	if len(seen) > 0 {
		want++
	}
	p := eventPage{Entries: eventLines{keep: r.keep, parse: r.parse}}
	if err := postLogs(context.WithValue(ctx, eventPageKey{}, true), r.api, listBody(r.project, filter, tok, min(want, 1000)), &p); err != nil {
		return p, err
	}
	p.keys = make(map[logKey]bool, len(p.Entries.lines))
	for _, l := range p.Entries.lines {
		p.keys[l.key] = true
	}
	p.Entries.lines = slices.DeleteFunc(p.Entries.lines, func(l eventLine) bool { return l.key.id != "" && seen[l.key] })
	r.count.Add(len(p.Entries.lines))
	return p, nil
}

// eventPage is the answer of entries:list.
type eventPage struct {
	Entries eventLines `json:"entries"`
	Next    string     `json:"nextPageToken"`
	keys    map[logKey]bool
}

// decode reads the page from the connection, one line after the other. A page
// has up to 6.5 MB, and the CLI reads 8 pages at the same time: with the full
// answers in memory, "jobvm timeline" needed 340 MB for one day (2026-12-25).
func (p *eventPage) decode(d *json.Decoder) error {
	if t, err := d.Token(); err != nil {
		return err
	} else if t != json.Delim('{') {
		return errors.New("the answer is not an object")
	}
	for d.More() {
		k, err := d.Token()
		if err != nil {
			return err
		}
		switch k {
		case "entries":
			err = p.Entries.decode(d)
		case "nextPageToken":
			err = d.Decode(&p.Next)
		default:
			err = d.Decode(new(json.RawMessage))
		}
		if err != nil {
			return err
		}
	}
	_, err := d.Token() // the end of the object, or the error that stopped More
	return err
}

// eventLine is one log line; give is nil when the line does not count.
type eventLine struct {
	key  logKey
	give func() error
	// What Origin.Wrote needs.
	origin   string
	received time.Time
}

// eventLines decodes one line after the other and keeps only the event and
// the details in keep. A job.timeline line of 30 KB of JSON is about 75 KB
// as maps, and 70 % of it is the job profile.
type eventLines struct {
	keep  []string
	parse lineParser
	lines []eventLine
}

// UnmarshalJSON implements json.Unmarshaler.
func (e *eventLines) UnmarshalJSON(b []byte) error {
	return e.decode(json.NewDecoder(bytes.NewReader(b)))
}

func (e *eventLines) decode(d *json.Decoder) error {
	e.lines = nil
	if t, err := d.Token(); err != nil || t == nil { // null: no lines
		return err
	} else if t != json.Delim('[') {
		return errors.New("the entries are not a list")
	}
	for d.More() {
		var l struct {
			InsertID  string                     `json:"insertId"`
			Timestamp time.Time                  `json:"timestamp"`
			Received  time.Time                  `json:"receiveTimestamp"`
			LogName   string                     `json:"logName"`
			Payload   map[string]json.RawMessage `json:"jsonPayload"`
		}
		if err := d.Decode(&l); err != nil {
			return err
		}
		f, err := eventFields(l.Payload, e.keep)
		if err != nil {
			return err
		}
		line := eventLine{key: logKey{log: l.LogName, id: l.InsertID, at: l.Timestamp.UnixNano()}, give: e.parse(l.Timestamp, f), received: l.Received}
		_ = json.Unmarshal(l.Payload[events.OriginField], &line.origin) // not a text: not the value of the controller
		e.lines = append(e.lines, line)
	}
	_, err := d.Token() // the end of the list: an answer that stops here is an error
	return err
}

// eventFields decodes the fields of a line, and of the details only those
// in keep (nil: all). "a.b" is the field b of the object a only.
func eventFields(raw map[string]json.RawMessage, keep []string) (map[string]any, error) {
	f := make(map[string]any, len(raw))
	for k, v := range raw {
		if k == events.OriginField {
			continue // no report shows it
		}
		if k == "details" && keep != nil {
			var all map[string]json.RawMessage
			if json.Unmarshal(v, &all) != nil {
				continue // not an object: a record has no such details
			}
			some := map[string]json.RawMessage{}
			parts, objs := map[string]map[string]json.RawMessage{}, map[string]map[string]json.RawMessage{}
			for _, name := range keep {
				name, field, part := strings.Cut(name, ".")
				d, ok := all[name]
				if !ok {
					continue
				}
				if !part {
					some[name] = d
					continue
				}
				if parts[name] == nil {
					parts[name] = map[string]json.RawMessage{}
					var o map[string]json.RawMessage
					_ = json.Unmarshal(d, &o) // not an object: it has no such field
					objs[name] = o
				}
				if v, ok := objs[name][field]; ok {
					parts[name][field] = v
				}
			}
			if len(some)+len(parts) == 0 {
				continue
			}
			d, err := eventFields(some, nil)
			if err != nil {
				return nil, err
			}
			for name, o := range parts {
				if d[name], err = eventFields(o, nil); err != nil {
					return nil, err
				}
			}
			f[k] = d
			continue
		}
		var x any
		if err := json.Unmarshal(v, &x); err != nil {
			return nil, err
		}
		f[k] = x
	}
	return f, nil
}
