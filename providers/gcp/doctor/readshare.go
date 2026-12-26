// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The read of all lines of a long period with few calls, for "jobvm cost". One
// call gives at most 1000 lines, and Cloud Logging allows 60 calls in one minute.
// ReadRepoEventsFast makes many small parts, and the last page of each part is
// not full: 30 days of cost lines needed 61 calls for 41 full pages, so the
// command waited for the next minute (2026-12-25). Here a part is a chain of
// pages. A free reader takes the older half of the part with the most pages
// left, so all readers end at about the same time.

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/reqwork"
)

// sharePages is the least number of pages left in a part that a free reader
// divides.
const sharePages = 3

// shareRead reads a period with some readers.
type shareRead struct {
	w       windowRead              // only for page; its filter has no origin
	origin  func() (Origin, string) // the origin and the filter with it
	readers int
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	mu    sync.Mutex
	seen  map[logKey]bool // all lines: a line counts one time
	parts []*sharePart
	err   error
}

// sharePart is the time from from to top. The lines come newest first.
type sharePart struct {
	top   int64
	upper string // the filter for top
	open  bool   // the first page has no origin in its filter (readParts)

	// Under the mutex of shareRead.
	from  int64 // a reader that takes the older half moves it
	last  int64 // the time of the oldest line so far
	pages int64
	// span is the time of the last page; 0: not known. A page of a short burst has
	// a part of the mean time: else the parts after a burst have no end.
	span  int64
	busy  bool
	lines []eventLine
}

// readShared is readParts for a caller that needs all lines: with an error, it
// gives none. cut: there are more than max lines, and it gives the newest ones.
func readShared(ctx context.Context, api API, project string, filter func(Origin) string, origin func() Origin, since time.Time, max int, what string, parse lineParser) (cut bool, err error) {
	ctx, count := progress.Reading(core.WithQuotaWait(ctx, nil), what)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r := &shareRead{w: windowRead{api: api, project: project, filter: filter(Origin{}), parse: parse, max: max, count: count},
		readers: eventReaders, cancel: cancel, seen: map[logKey]bool{}}
	if a, ok := api.(*HTTPAPI); ok && a.readers > 0 {
		r.readers = a.readers
	}
	r.origin = sync.OnceValues(func() (Origin, string) { o := origin(); return o, filter(o) })
	from, to := since.UnixNano(), time.Now().UnixNano()
	step := (to - from) / readPartCount
	r.mu.Lock()
	for i := range int64(readPartCount) {
		p := &sharePart{top: to - i*step, from: to - (i+1)*step, open: true}
		if i > 0 { // the newest part has no end: the clock of Cloud Logging can be ahead
			p.upper = timeBorder("<", p.top)
		}
		if i == readPartCount-1 {
			p.from = from
		}
		r.start(ctx, p)
	}
	r.mu.Unlock()
	r.wg.Wait()
	if r.err != nil {
		return false, r.err
	}
	slices.SortFunc(r.parts, func(a, b *sharePart) int { return cmp.Compare(b.top, a.top) })
	n := 0
	for _, p := range r.parts {
		for _, l := range p.lines {
			if n++; n > max {
				return true, nil
			}
			if l.give != nil {
				if err := l.give(); err != nil {
					return false, err
				}
			}
		}
	}
	return false, nil
}

// start starts the read of a part. The caller holds the mutex.
func (r *shareRead) start(ctx context.Context, p *sharePart) {
	p.last, p.busy = p.top, true
	r.parts = append(r.parts, p)
	from := p.from // of the filter: p.from can move
	r.wg.Go(func() {
		err := reqwork.Catch("the read of a part of the log", func() error { return r.read(ctx, p, from) })
		r.mu.Lock()
		defer r.mu.Unlock()
		p.busy = false
		if err != nil {
			if r.err == nil {
				r.err = err
			}
			r.cancel()
			return
		}
		r.share(ctx)
	})
}

// share gives the older half of the longest parts to the free readers. The
// caller holds the mutex.
func (r *shareRead) share(ctx context.Context) {
	for r.err == nil {
		busy := 0
		var most *sharePart
		left := float64(sharePages)
		for _, p := range r.parts {
			if !p.busy {
				continue
			}
			busy++
			if n := float64(p.last-p.from) / float64(p.span); p.span > 0 && n >= left && !r.enough(p) {
				most, left = p, n
			}
		}
		if most == nil || busy >= r.readers {
			return
		}
		mid := most.from + (most.last-most.from)/2
		p := &sharePart{top: mid, from: most.from, upper: timeBorder("<", mid), span: most.span}
		most.from = mid // its next page drops the lines before mid, also when the call runs now
		r.start(ctx, p)
	}
}

// enough tells if the parts that are newer than p, and p, have all lines that
// the caller wants, and one more: it shows that the result is cut. The caller holds the mutex.
func (r *shareRead) enough(p *sharePart) bool {
	n := 0
	for _, x := range r.parts {
		if x.top >= p.top {
			n += len(x.lines)
		}
	}
	return n > r.w.max
}

// read reads the pages of a part until its start. from is the start in the filter.
func (r *shareRead) read(ctx context.Context, p *sharePart, from int64) error {
	list := pages.Guard{Most: maxLogPages}
	upper := p.upper
	for tok := ""; ; {
		filter := r.w.filter
		if !p.open {
			ctx = bulkLogs(ctx)
			_, filter = r.origin()
		}
		page, err := r.w.page(ctx, filter+timeBorder(">=", from)+upper, tok, 1000, nil)
		if err != nil {
			return err
		}
		newFilter := false
		if p.open {
			p.open = false
			if o, f := r.origin(); f != filter {
				n := len(page.Entries.lines)
				page.Entries.lines = slices.DeleteFunc(page.Entries.lines, func(l eventLine) bool {
					return !o.Wrote(LogEntry{origin: l.origin, ReceiveTime: l.received})
				})
				if page.Next != "" && len(page.Entries.lines) < n {
					continue // the same page with the other filter
				}
				newFilter = true
			}
		}
		done, err := r.add(ctx, p, page, from)
		if done || err != nil {
			return err
		}
		if newFilter { // the token is not for the filter with the origin
			// The border is the last line of this page. p.last is not later than the
			// start of the read, and lines can be newer than that.
			if ls := page.Entries.lines; len(ls) > 0 {
				upper = timeBorder("<=", ls[len(ls)-1].key.at)
			}
			continue
		}
		if err := list.Next(page.Next); err != nil {
			return fmt.Errorf("read the log: %w", err)
		}
		tok = page.Next
	}
}

// add takes the lines of a page. done: the part has all its lines.
func (r *shareRead) add(ctx context.Context, p *sharePart, page eventPage, from int64) (done bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	before := p.last
	for _, l := range page.Entries.lines {
		at := l.key.at
		if at < from || p.upper != "" && at >= p.top {
			return false, fmt.Errorf("read the log: %w: a line is not in the time of the filter", pages.ErrIncomplete)
		}
		p.last = min(p.last, at)
		if at < p.from || l.key.id != "" && r.seen[l.key] {
			continue // of the reader with the older half, or the last line of the page before
		}
		r.seen[l.key] = true
		p.lines = append(p.lines, l)
	}
	if len(page.Entries.lines) > 0 {
		// The time with no lines before a burst counts too, so the first pages of a
		// burst are not divided. Without it, the readers divide the empty time after
		// the burst: 80 calls and not 50 for 41,000 lines of one hour (in a test).
		p.pages++
		p.span = max(before-p.last, (p.top-p.last)/p.pages/4, int64(time.Second))
	}
	// A line before p.from is the proof that no line of the part is missing.
	if page.Next == "" || p.last < p.from || r.enough(p) {
		return true, nil
	}
	r.share(ctx)
	return false, nil
}
