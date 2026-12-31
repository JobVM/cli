// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"sync"
	"time"
)

// MaxQuotaWait is the most time that a command or a page waits after the
// HTTP 429 answers of a read quota. The quota is for one minute. It is
// longer than the sum of the waits of one read (65 s): each real wait ends a
// little late, and with a limit of exactly 65 s the last wait of 30 s never
// started, so the read ended after 35 s.
const MaxQuotaWait = 75 * time.Second

// waitLimit is the wait time of one command or page. Reads that wait at
// the same time use it one time.
type waitLimit struct {
	mu      sync.Mutex
	left    time.Duration
	waiting int
	since   time.Time // the start of the wait, with waiting > 0
	note    func(time.Duration)
	paused  time.Time // the end of the wait that NotePause told last
	short   bool      // WithShortWait: a pause of NotePause counts too
	until   time.Time // WithWaitEnd: no wait ends later; zero: no such time
}

// ErrReadQuota is the error of a read that stops because the quota of
// reads in one minute is full.
var ErrReadQuota = errors.New("the quota of 60 reads of Cloud Logging in one minute for a project is full; try again in one minute")

type waitLimitKey struct{}

// WithQuotaWait gives ctx one total limit (MaxQuotaWait) for the waits of
// all its reads. note, when it is not nil, gets each wait before it starts,
// but not one that runs next to another one. A ctx that has a limit keeps
// it.
func WithQuotaWait(ctx context.Context, note func(wait time.Duration)) context.Context {
	if _, ok := ctx.Value(waitLimitKey{}).(*waitLimit); ok {
		return ctx
	}
	return NewQuotaWait(ctx, note)
}

// NewQuotaWait is WithQuotaWait with a new limit, also when ctx has one. It is
// for each command or call of a process that does more than one, for example
// "jobvm mcp": a call must not use the limit of the next one.
func NewQuotaWait(ctx context.Context, note func(wait time.Duration)) context.Context {
	return context.WithValue(ctx, waitLimitKey{}, &waitLimit{left: MaxQuotaWait, note: note})
}

// WithShortWait gives ctx the limit d for the waits of all its reads, in place
// of the limit that ctx has. A pause before a call counts too (PauseFits). It
// is for a command that can use a part of the data.
func WithShortWait(ctx context.Context, d time.Duration) context.Context {
	l := &waitLimit{left: d, short: true}
	if old, ok := ctx.Value(waitLimitKey{}).(*waitLimit); ok {
		l.note = old.note
	}
	return context.WithValue(ctx, waitLimitKey{}, l)
}

// WithWaitEnd is WithShortWait for a caller that has d in all: also the time
// of the reads before a wait counts. Only a wait that would end later gives an
// error. A read that needs no wait can take longer.
func WithWaitEnd(ctx context.Context, d time.Duration) context.Context {
	ctx = WithShortWait(ctx, d)
	ctx.Value(waitLimitKey{}).(*waitLimit).until = time.Now().Add(d)
	return ctx
}

// PauseFits tells if a read can wait d before its call.
func PauseFits(ctx context.Context, d time.Duration) bool {
	l, _ := ctx.Value(waitLimitKey{}).(*waitLimit)
	if l == nil || !l.short {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return d <= l.left && !l.late(d)
}

// late tells if a wait of d ends after the time of WithWaitEnd.
func (l *waitLimit) late(d time.Duration) bool {
	return !l.until.IsZero() && time.Now().Add(d).After(l.until)
}

// QuotaWait waits d and tells if the caller can try again. It is false at
// once when d does not fit in the limit of ctx (WithQuotaWait) or before
// its deadline, and as soon as ctx ends. A ctx without a limit never waits.
func QuotaWait(ctx context.Context, d time.Duration) bool {
	l, _ := ctx.Value(waitLimitKey{}).(*waitLimit)
	if l == nil || ctx.Err() != nil {
		return false
	}
	if end, ok := ctx.Deadline(); ok && time.Until(end) <= d {
		return false
	}
	if !l.start(d) {
		return false
	}
	defer l.end()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// notePauseMin is the shortest pause that NotePause tells.
const notePauseMin = 3 * time.Second

// NotePause tells the note of ctx (WithQuotaWait) that a read waits d
// before its call, to stay below the read quota. This wait is no part of
// the limit: a long read needs it to continue. Reads that wait at the same
// time give one note.
func NotePause(ctx context.Context, d time.Duration) {
	l, _ := ctx.Value(waitLimitKey{}).(*waitLimit)
	if l == nil || l.note == nil || d <= notePauseMin {
		return
	}
	l.mu.Lock()
	var note func(time.Duration)
	if now := time.Now(); !now.Before(l.paused) {
		l.paused = now.Add(d)
		note = l.note
	}
	l.mu.Unlock()
	if note != nil {
		note(d)
	}
}

func (l *waitLimit) start(d time.Duration) bool {
	l.mu.Lock()
	now, left := time.Now(), l.left
	if l.waiting > 0 {
		left -= now.Sub(l.since)
	}
	if d > left || l.late(d) {
		l.mu.Unlock()
		return false
	}
	var note func(time.Duration)
	if l.waiting == 0 {
		l.since = now
		note = l.note
	}
	l.waiting++
	l.mu.Unlock()
	if note != nil {
		note(d)
	}
	return true
}

func (l *waitLimit) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.waiting--; l.waiting == 0 {
		l.left -= time.Since(l.since)
	}
}
