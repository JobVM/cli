// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
)

// Cloud Logging allows 60 entries:list calls in one minute for a project
// and answers each call more with HTTP 429. HTTPAPI counts its own calls:
// a call over the limit waits until the oldest call is one minute old. A
// read of many pages at the same time (bulkLogs) stops earlier, so that a
// doctor check or a job page can still read.
const (
	logCallsMinute = 60
	logCallsBulk   = 45
	// cliCallsBulk is logCallsBulk for the CLI: one command has few other calls.
	// 30 days of a busy install need a little more than 50 calls for the cost lines; with
	// 45 the command waited for the next minute (2026-12-25). The other 5 are for
	// the controller and other commands; after an HTTP 429 each of them tries again.
	cliCallsBulk = 55
)

// logRetryWaits are the times that postLogs waits after an HTTP 429 of
// Cloud Logging. The sum is more than one minute: the quota is for one
// minute, and other programs also read the logs of the project. The waits
// of all reads of a command or a page have one limit (core.WithQuotaWait).
var logRetryWaits = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

// postLogs is the entries:list call of all log readers. After an HTTP 429
// it waits and asks for the same page again, so a read keeps the pages
// that it has. Only this call tries again: it changes nothing. It returns
// the error at once when the wait does not end before the time limit of
// ctx: the caller then has time to use its part.
func postLogs(ctx context.Context, api API, body map[string]any, out any) error {
	for i := 0; ; i++ {
		err := api.Post(ctx, loggingAPI+"entries:list", body, out)
		var he *HTTPError
		if !errors.As(err, &he) || he.Code != http.StatusTooManyRequests {
			return err
		}
		if i >= len(logRetryWaits) {
			return fmt.Errorf("%w: %w", core.ErrReadQuota, err)
		}
		if !core.QuotaWait(ctx, logRetryWaits[i]) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("%w: %w", core.ErrReadQuota, err)
		}
	}
}

// waitFor waits d and calls note before. It returns an error at once, with
// no note, when ctx ends before that.
func waitFor(ctx context.Context, d time.Duration, note func()) error {
	if end, ok := ctx.Deadline(); ok && time.Until(end) <= d {
		return context.DeadlineExceeded
	}
	note()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type bulkKey struct{}

// bulkLogs marks the log calls of ctx as a read of many pages.
func bulkLogs(ctx context.Context) context.Context { return context.WithValue(ctx, bulkKey{}, true) }

// maxEventPages is the most pages of events in memory at the same time, for
// all calls of ReadEventsTogether with one client: two reads with all their
// eventReaders. Other reads of the logs take no part in it. One page needs
// about 28 MB during its decode. With no limit, four console pages at
// the same time needed 426 MB of heap in a test, and 270 MB with it
// (2026-12-23). The controller has 512 MiB.
const maxEventPages = 2 * eventReaders

type eventPageKey struct{}

// pageSlots limits the calls that get one page of events. The zero value is
// ready.
type pageSlots struct {
	n    int // 0: maxEventPages
	once sync.Once
	c    chan struct{}
}

// take waits for a free slot when ctx is of such a call. The caller calls
// free after the decode.
func (s *pageSlots) take(ctx context.Context) (free func(), err error) {
	if ctx.Value(eventPageKey{}) == nil {
		return func() {}, nil
	}
	s.once.Do(func() { s.c = make(chan struct{}, cmp.Or(s.n, maxEventPages)) })
	select {
	case s.c <- struct{}{}:
		return func() { <-s.c }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// logPace has the times of the log calls of the last minute. The zero
// value is ready.
type logPace struct {
	bulk  int // the limit of bulkLogs; 0: logCallsBulk
	mu    sync.Mutex
	calls []time.Time // the oldest first
}

// take takes one call, or waits for it.
func (p *logPace) take(ctx context.Context) error {
	limit := logCallsMinute
	if ctx.Value(bulkKey{}) != nil {
		limit = cmp.Or(p.bulk, logCallsBulk)
	}
	for {
		d := p.try(limit)
		if d <= 0 {
			return nil
		}
		if !core.PauseFits(ctx, d) {
			return core.ErrReadQuota
		}
		if waitFor(ctx, d, func() { core.NotePause(ctx, d) }) != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return core.ErrReadQuota // not the time limit: the quota is the cause
		}
	}
}

// try takes one call and returns 0, or returns the time to wait.
func (p *logPace) try(limit int) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for len(p.calls) > 0 && now.Sub(p.calls[0]) >= time.Minute {
		p.calls = p.calls[1:]
	}
	if n := len(p.calls); n >= limit {
		return time.Minute - now.Sub(p.calls[n-limit])
	}
	p.calls = append(p.calls, now)
	return 0
}
