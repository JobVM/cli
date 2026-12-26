// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/reqwork"
)

// The Events extension (io.modelcontextprotocol/events, SEP-3415, Beta) with
// the modes poll and push. The event types are in mcpeventtypes.go.
//
// The server keeps nothing for a client: the cursor has the position. The
// source is the event log of the controller, so a client can stop for some
// hours and then get the events that it missed. A webhook needs a server
// with a public address: this server has no such mode.

const (
	// eventSettle: a log line can come some seconds after its time. A poll
	// reads up to this time before now, so that no late line is lost.
	eventSettle = 20 * time.Second
	// eventReplay is the oldest position. An older cursor starts there, with
	// truncated true.
	eventReplay    = 24 * time.Hour
	eventReadMax   = 5000
	eventsDefault  = 50
	eventsMax      = 100
	minHeartbeatMs = 10_000
	maxHeartbeatMs = 5 * 60_000
	heartbeatMs    = 60_000
)

// eventPollEvery is the wait between two reads. Tests change it.
var eventPollEvery = 30 * time.Second

// occurrence is one event for the client. At and ID give the order.
type occurrence struct {
	At   time.Time
	ID   string
	Data map[string]any
}

// eventCursor is a position: all events before T are delivered, and at T the
// ones up to ID. Fails is for the event type check.failed: the checks that
// failed at the position.
type eventCursor struct {
	T     int64    `json:"t"`
	ID    string   `json:"i,omitempty"`
	Fails []string `json:"f,omitempty"`
}

func (c eventCursor) String() string {
	b, _ := json.Marshal(c)
	return "v1." + base64.RawURLEncoding.EncodeToString(b)
}

func parseCursor(s string) (c eventCursor, ok bool) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, "v1."))
	return c, strings.HasPrefix(s, "v1.") && err == nil && json.Unmarshal(b, &c) == nil && c.T > 0
}

// after tells if o is after the position c.
func (c eventCursor) after(o occurrence) bool {
	return cmp.Or(cmp.Compare(o.At.UnixNano(), c.T), strings.Compare(o.ID, c.ID)) > 0
}

// eventServer answers events/list, events/poll and events/stream.
type eventServer struct {
	// Read gives the events of the names (a comma list) since a time, the
	// newest first, at most max.
	Read func(ctx context.Context, since time.Time, names string, max int) ([]events.Record, error)
	// Checks gives the state of each check of the console. Nil: the event
	// type check.failed is not offered.
	Checks  func(ctx context.Context) ([]checkState, error)
	Exclude []string
	Now     func() time.Time // nil: time.Now

	mu    sync.Mutex
	reads map[string]*eventRead
}

// eventRead is one read of the log. The streams of the same event type use
// one read.
type eventRead struct {
	mu   sync.Mutex
	from time.Time
	at   time.Time
	rs   []events.Record
	cut  bool // the read stopped at its limit: the oldest events are missing
}

func (e *eventServer) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e *eventServer) read(ctx context.Context, since time.Time, names string) (rs []events.Record, cut bool, err error) {
	e.mu.Lock()
	r := e.reads[names]
	if r == nil {
		if e.reads == nil {
			e.reads = map[string]*eventRead{}
		}
		r = &eventRead{}
		e.reads[names] = r
	}
	e.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	now := e.now()
	if r.at.IsZero() || now.Sub(r.at) >= eventPollEvery/3 || since.Before(r.from) {
		err := reqwork.Catch("the read of the events", func() (err error) {
			ctx, cancel := context.WithTimeout(withQuotaNote(ctx), time.Minute)
			defer cancel()
			rs, err = e.Read(ctx, since, names, eventReadMax)
			return err
		})
		if err != nil {
			return nil, false, err
		}
		r.from, r.at, r.rs, r.cut = since, now, rs, len(rs) >= eventReadMax
	}
	return r.rs, r.cut, nil
}

// subscription is one checked request.
type subscription struct {
	typ       *eventType
	args      eventArgs
	cursor    *eventCursor // nil: start from now
	maxAge    time.Duration
	max       int
	heartbeat time.Duration
}

func (e *eventServer) parse(m rpcMsg) (*subscription, *rpcErr) {
	var p struct {
		Name        string          `json:"name"`
		Arguments   json.RawMessage `json:"arguments"`
		Cursor      *string         `json:"cursor"`
		MaxAgeMs    *int64          `json:"maxAgeMs"`
		MaxEvents   *int            `json:"maxEvents"`
		HeartbeatMs int64           `json:"heartbeatMs"`
	}
	bad := func(text string) (*subscription, *rpcErr) { return nil, &rpcErr{Code: rpcInvalidParams, Message: text} }
	if err := json.Unmarshal(m.Params, &p); err != nil {
		return bad("params: want name, arguments and cursor")
	}
	sub := &subscription{max: eventsDefault, typ: e.find(p.Name)}
	if sub.typ == nil {
		return nil, &rpcErr{Code: rpcNotFound, Message: "NotFound", Data: map[string]any{"kind": "event"}}
	}
	var err error
	if sub.args, err = sub.typ.parse(p.Arguments); err != nil {
		return bad(err.Error())
	}
	if optimizewire.RepoIn(e.Exclude, sub.args.Repo) {
		return nil, &rpcErr{Code: rpcForbidden, Message: "Forbidden", Data: map[string]any{"reason": "the repository is excluded"}}
	}
	if p.Cursor != nil {
		c, ok := parseCursor(*p.Cursor)
		if !ok {
			return bad("cursor: not a cursor of this server")
		}
		sub.cursor = &c
	}
	if p.MaxAgeMs != nil {
		if *p.MaxAgeMs < 0 {
			return bad("maxAgeMs: want 0 or more")
		}
		sub.maxAge = max(time.Duration(min(*p.MaxAgeMs, eventReplay.Milliseconds()))*time.Millisecond, time.Millisecond)
	}
	if p.MaxEvents != nil {
		if *p.MaxEvents < 1 {
			return bad("maxEvents: want 1 or more")
		}
		sub.max = min(*p.MaxEvents, eventsMax)
	}
	ms := p.HeartbeatMs
	if ms <= 0 {
		ms = heartbeatMs
	}
	sub.heartbeat = time.Duration(min(max(ms, minHeartbeatMs), maxHeartbeatMs)) * time.Millisecond
	return sub, nil
}

// batch is the result of one read of a subscription.
type batch struct {
	events    []occurrence
	cursor    eventCursor
	truncated bool
	more      bool
}

// next gives the events after the cursor of the subscription.
func (e *eventServer) next(ctx context.Context, sub *subscription) (*batch, error) {
	horizon := e.now().Add(-eventSettle)
	if sub.typ.state {
		return e.nextState(ctx, sub, horizon)
	}
	if sub.cursor == nil {
		return &batch{cursor: eventCursor{T: horizon.UnixNano()}}, nil
	}
	b := &batch{}
	pos := *sub.cursor
	floor := horizon.Add(-eventReplay)
	if sub.maxAge > 0 {
		floor = e.now().Add(-sub.maxAge)
	}
	if pos.T < floor.UnixNano() {
		pos, b.truncated = eventCursor{T: floor.UnixNano()}, true
	}
	from := time.Unix(0, pos.T)
	if !from.Before(horizon) {
		b.cursor = pos
		return b, nil
	}
	since := from.Add(-sub.typ.lookback(sub.args)).Truncate(time.Second)
	rs, cut, err := e.read(ctx, since, sub.typ.names)
	if err != nil {
		return nil, err
	}
	b.truncated = b.truncated || cut && rs[len(rs)-1].Time.After(since)
	seen := map[string]bool{}
	for _, o := range sub.typ.derive(rs, sub.args) {
		repo, _ := o.Data["repo"].(string)
		switch {
		case seen[o.ID] || !pos.after(o) || !o.At.Before(horizon):
			continue
		case optimizewire.RepoIn(e.Exclude, repo), sub.args.Repo != "" && !strings.EqualFold(repo, sub.args.Repo):
			continue
		case repo == "" && len(e.Exclude) > 0 && sub.typ.hasRepo:
			continue // it can be an event of an excluded repository
		}
		seen[o.ID] = true
		b.events = append(b.events, o)
	}
	slices.SortFunc(b.events, func(x, y occurrence) int { return cmp.Or(x.At.Compare(y.At), strings.Compare(x.ID, y.ID)) })
	b.cursor = eventCursor{T: horizon.UnixNano()}
	if len(b.events) > sub.max {
		b.events, b.more = b.events[:sub.max], true
		last := b.events[sub.max-1]
		b.cursor = eventCursor{T: last.At.UnixNano(), ID: last.ID}
	}
	return b, nil
}

// nextState compares the checks of now with the checks of the cursor.
func (e *eventServer) nextState(ctx context.Context, sub *subscription, horizon time.Time) (*batch, error) {
	var cs []checkState
	err := reqwork.Catch("the read of the checks", func() (err error) { cs, err = e.Checks(ctx); return err })
	if err != nil {
		return nil, err
	}
	b := &batch{cursor: eventCursor{T: e.now().UnixNano()}}
	old := map[string]bool{}
	if sub.cursor != nil {
		for _, id := range sub.cursor.Fails {
			old[id] = true
		}
	}
	for _, c := range cs {
		// A check that did not run (SKIP) says nothing: the last state stays.
		failed := c.Status == "FAIL" || c.Status == "SKIP" && old[c.ID]
		delete(old, c.ID)
		if !failed {
			continue
		}
		if c.Status == "FAIL" && sub.cursor != nil && !slices.Contains(sub.cursor.Fails, c.ID) {
			if len(b.events) == sub.max {
				b.more = true // not in the cursor: the next poll gives it
				continue
			}
			b.events = append(b.events, occurrence{At: e.now(), ID: "check.failed/" + c.ID + "/" + time.Unix(0, sub.cursor.T).UTC().Format("20060102T150405.000Z"),
				Data: map[string]any{"check_id": c.ID, "title": c.Title}})
		}
		b.cursor.Fails = append(b.cursor.Fails, c.ID)
	}
	for id := range old { // the read has no such check now
		b.cursor.Fails = append(b.cursor.Fails, id)
	}
	slices.Sort(b.cursor.Fails)
	return b, nil
}

// wireEvent is one occurrence in the form of the extension.
func (t *eventType) wireEvent(o occurrence) map[string]any {
	return map[string]any{"eventId": o.ID, "name": t.Name, "timestamp": o.At.UTC().Format(time.RFC3339Nano), "data": o.Data}
}

// eventError hides the text of the upstream: it can name the project.
func eventError(err error) (e *rpcErr, denied bool) {
	text := err.Error()
	if strings.Contains(text, "403") || strings.Contains(text, "PERMISSION_DENIED") {
		return &rpcErr{Code: rpcForbidden, Message: "Forbidden", Data: map[string]any{"reason": "the credentials of this session cannot read the events (roles/logging.viewer)"}}, true
	}
	reason := "the read of the events failed"
	if errors.Is(err, context.DeadlineExceeded) {
		reason = "the read of the events took too long"
	}
	return &rpcErr{Code: rpcInternal, Message: "UpstreamError", Data: map[string]any{"reason": reason}}, false
}

// handle answers events/list and events/poll.
func (e *eventServer) handle(ctx context.Context, m rpcMsg) (map[string]any, *rpcErr, bool) {
	switch m.Method {
	case "events/list":
		var out []map[string]any
		for _, t := range e.types() {
			out = append(out, map[string]any{"name": t.Name, "title": t.Title, "description": t.Description, "delivery": []string{"poll", "push"},
				"inputSchema": t.input, "payloadSchema": t.payload})
		}
		return cached(map[string]any{"events": out}, listTTLms, "private"), nil, true
	case "events/poll":
		sub, rerr := e.parse(m)
		if rerr != nil {
			return nil, rerr, true
		}
		b, err := e.next(ctx, sub)
		if err != nil {
			rerr, _ := eventError(err)
			return nil, rerr, true
		}
		evs := []map[string]any{}
		for _, o := range b.events {
			evs = append(evs, sub.typ.wireEvent(o))
		}
		return map[string]any{"events": evs, "cursor": b.cursor.String(), "truncated": b.truncated, "hasMore": b.more,
			"nextPollMs": eventPollEvery.Milliseconds()}, nil, true
	case "events/subscribe", "events/unsubscribe":
		return nil, &rpcErr{Code: rpcUnsupported, Message: "Unsupported", Data: map[string]any{"feature": "deliveryMode", "value": "webhook"}}, true
	}
	return nil, nil, false
}

// stream is events/stream: it sends the events until the client ends it.
func (e *eventServer) stream(ctx context.Context, notify func(string, map[string]any), m rpcMsg) (map[string]any, *rpcErr) {
	sub, rerr := e.parse(m)
	if rerr != nil {
		return nil, rerr
	}
	meta := map[string]any{metaSubscriber: m.ID}
	b, err := e.next(ctx, sub)
	if err != nil {
		rerr, _ := eventError(err)
		return nil, rerr
	}
	last := time.Now()
	say := func(kind string, p map[string]any) {
		last = time.Now()
		p["_meta"] = meta
		notify("notifications/events/"+kind, p)
	}
	active := func(c eventCursor, cut bool) {
		say("active", map[string]any{"cursor": c.String(), "truncated": cut, "heartbeatMs": sub.heartbeat.Milliseconds()})
	}
	start := b.cursor
	if sub.cursor != nil {
		start = *sub.cursor
	}
	active(start, b.truncated)
	final := map[string]any{"_meta": meta}
	first := true
	for {
		if b != nil {
			if b.truncated && !first {
				active(b.cursor, true)
			}
			for i, o := range b.events {
				if ctx.Err() != nil {
					return final, nil
				}
				w := sub.typ.wireEvent(o)
				switch {
				case i == len(b.events)-1:
					w["cursor"] = b.cursor.String()
				case sub.typ.state: // one read has one position: the old one, until the last event
					w["cursor"] = sub.cursor.String()
				default:
					w["cursor"] = eventCursor{T: o.At.UnixNano(), ID: o.ID}.String()
				}
				say("event", w)
			}
			c := b.cursor
			sub.cursor, sub.maxAge = &c, 0
		}
		first = false
		if time.Since(last) >= sub.heartbeat {
			say("heartbeat", map[string]any{"cursor": sub.cursor.String()})
		}
		wait := min(eventPollEvery, sub.heartbeat)
		if b != nil && b.more {
			wait = eventPollEvery / 30 // the rest of a long list, not all at once
		}
		select {
		case <-ctx.Done():
			return final, nil
		case <-time.After(wait):
		}
		if b, err = e.next(ctx, sub); err != nil {
			b = nil
			if ctx.Err() != nil {
				return final, nil
			}
			rerr, denied := eventError(err)
			if denied {
				say("terminated", map[string]any{"error": rerr})
				return final, nil
			}
			say("error", map[string]any{"error": rerr})
		}
	}
}
