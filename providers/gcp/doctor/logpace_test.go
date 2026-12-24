// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
)

// limitedLogs is pagedLogs with an HTTP 429 for the calls in bad.
type limitedLogs struct {
	pagedLogs
	calls int
	bad   func(call int) bool
}

func (l *limitedLogs) Post(ctx context.Context, url string, in, out any) error {
	l.calls++
	if l.bad(l.calls) {
		return &HTTPError{Code: http.StatusTooManyRequests, Msg: "Quota exceeded for quota metric 'Read requests'"}
	}
	return l.pagedLogs.Post(ctx, url, in, out)
}

// An HTTP 429 in the middle of a read lost all pages that the read had.
func TestReadLogs429(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &limitedLogs{pagedLogs: pagedLogs{n: 2500}, bad: func(c int) bool { return c == 2 || c == 3 || c == 5 }}
		start := time.Now()
		es, err := ReadLogs(t.Context(), l, proj, "f", 5000)
		if err != nil || len(es) != 2500 {
			t.Fatalf("%d lines, %v", len(es), err)
		}
		// Page 2 waits 5 s and 10 s, page 3 waits 5 s.
		if took := time.Since(start); took != 20*time.Second {
			t.Errorf("the read took %s", took)
		}
		// A project that stays over its limit: the read ends.
		l = &limitedLogs{pagedLogs: pagedLogs{n: 2500}, bad: func(c int) bool { return c > 1 }}
		start = time.Now()
		_, err = ReadLogs(t.Context(), l, proj, "f", 5000)
		var he *HTTPError
		if took := time.Since(start); !errors.As(err, &he) || he.Code != 429 || !errors.Is(err, core.ErrReadQuota) || took != 65*time.Second {
			t.Errorf("after %s: %v", took, err)
		}
		// The time limit ends before the wait: no wait, and the 429 is the
		// reason.
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		defer cancel()
		l.calls, start = 0, time.Now()
		if _, err = ReadLogs(ctx, l, proj, "f", 5000); !errors.As(err, &he) || time.Since(start) != 0 {
			t.Errorf("after %s: %v", time.Since(start), err)
		}
	})
}

// Each real wait ends a little late. A read still gets all its waits: the
// quota of one minute is free only after the last one.
func TestReadLogs429LateWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &limitedLogs{pagedLogs: pagedLogs{n: 5}, bad: func(c int) bool { return c <= len(logRetryWaits) }}
		// The note runs in the wait time: it makes each wait 200 ms longer.
		ctx := core.WithQuotaWait(t.Context(), func(time.Duration) { time.Sleep(200 * time.Millisecond) })
		start := time.Now()
		es, err := ReadLogs(ctx, l, proj, "f", 10)
		if took := time.Since(start); err != nil || len(es) != 5 || took < time.Minute {
			t.Errorf("%d lines after %s and %d calls: %v", len(es), took, l.calls, err)
		}
	})
}

// All reads of one command have one limit: 75 s, not 75 s for each read. A
// cancel ends the wait at once.
func TestReadLogs429OneLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &limitedLogs{pagedLogs: pagedLogs{n: 5}, bad: func(int) bool { return true }}
		ctx := core.WithQuotaWait(t.Context(), nil)
		start := time.Now()
		for range 3 {
			if _, err := ReadLogs(ctx, l, proj, "f", 10); err == nil {
				t.Fatal("no error")
			}
			if _, err := ReadEvents(ctx, l, Origin{}, proj, "jobvm", now, "", 10); err == nil {
				t.Fatal("no error")
			}
		}
		if took := time.Since(start); took != core.MaxQuotaWait {
			t.Errorf("6 reads waited %s", took)
		}
		cctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		start = time.Now()
		if _, err := ReadLogs(cctx, l, proj, "f", 10); !errors.Is(err, context.Canceled) || time.Since(start) != time.Second {
			t.Errorf("cancel: %v after %s", err, time.Since(start))
		}
	})
}

// A write is never sent again.
func TestWriteNotAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		n := 0
		a := &HTTPAPI{Token: "x", Client: &http.Client{Transport: tripFunc(func(*http.Request) (*http.Response, error) {
			n++
			return &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})}}
		ctx := core.WithQuotaWait(t.Context(), nil)
		start := time.Now()
		e1 := a.Post(ctx, iamAPI+"projects/p/serviceAccounts", map[string]any{}, nil)
		e2 := a.Patch(ctx, quotasAPI+"x", map[string]any{}, nil)
		if e1 == nil || e2 == nil || n != 2 || time.Since(start) != 0 {
			t.Errorf("%d calls in %s: %v, %v", n, time.Since(start), e1, e2)
		}
	})
}

// Another error is not a reason to wait.
func TestReadLogsOtherError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFake()
		f.set("POST", loggingAPI+"entries:list", &HTTPError{Code: 403, Msg: "no"})
		start := time.Now()
		if _, err := ReadLogs(t.Context(), f, proj, "f", 10); err == nil || time.Since(start) != 0 || len(f.calls) != 1 {
			t.Errorf("%v after %s and %d calls", err, time.Since(start), len(f.calls))
		}
	})
}

type tripFunc func(*http.Request) (*http.Response, error)

func (f tripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLogCallsInOneMinute(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var at []time.Duration
		var urls []string
		a := &HTTPAPI{Token: "x", Client: &http.Client{Transport: tripFunc(func(r *http.Request) (*http.Response, error) {
			at, urls = append(at, time.Since(start)), append(urls, r.URL.String())
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})}}
		call := func(ctx context.Context) error {
			var out struct{}
			return a.Post(ctx, loggingAPI+"entries:list", map[string]any{}, &out)
		}
		bulk := bulkLogs(t.Context())
		for range 46 {
			if err := call(bulk); err != nil {
				t.Fatal(err)
			}
			time.Sleep(100 * time.Millisecond)
		}
		// Call 46 of a page waits for call 1 to be one minute old.
		if at[44] != 4400*time.Millisecond || at[45] != time.Minute {
			t.Errorf("call 45 at %s, call 46 at %s", at[44], at[45])
		}
		// In that time, another read still gets its call. With no call
		// free before its time limit, a read ends at once.
		time.Sleep(2 * time.Minute)
		at, start = nil, time.Now()
		for range 45 {
			_ = call(bulk)
		}
		for range 15 {
			if err := call(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		if at[59] != 0 {
			t.Errorf("call 60 waited %s", at[59])
		}
		ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
		defer cancel()
		if err := call(ctx); !errors.Is(err, core.ErrReadQuota) || errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 0 || len(at) != 60 {
			t.Errorf("call 61: %v after %s", err, time.Since(start))
		}
		// Without the pretty print a page has a third of the bytes.
		if urls[0] != loggingAPI+"entries:list?prettyPrint=false" {
			t.Errorf("URL %s", urls[0])
		}
		// Other APIs have no such limit.
		if err := a.Get(ctx, computeAPI+"projects/p", nil); err != nil || urls[len(urls)-1] != computeAPI+"projects/p" {
			t.Errorf("%v %s", err, urls[len(urls)-1])
		}
	})
}

// The time limit in the middle of an answer is a time limit, not bad JSON.
// A long read stood still for up to one minute with no message. Four
// readers that wait give one note, and a short wait gives none.
func TestLogPaceNote(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var notes []time.Duration
		ctx := bulkLogs(core.WithQuotaWait(t.Context(), func(d time.Duration) { notes = append(notes, d) }))
		start := time.Now()
		p := &logPace{}
		for range logCallsBulk {
			_ = p.take(ctx)
		}
		time.Sleep(10 * time.Second)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if err := p.take(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if len(notes) != 1 || notes[0] != 50*time.Second || time.Since(start) != time.Minute {
			t.Errorf("notes %v after %s, want one of 50s", notes, time.Since(start))
		}
		// The wait is no part of the limit for the waits after an HTTP 429.
		if !core.QuotaWait(ctx, core.MaxQuotaWait) {
			t.Error("the wait used the limit")
		}
		notes = nil
		q := &logPace{}
		for range logCallsBulk {
			_ = q.take(ctx)
		}
		time.Sleep(57 * time.Second)
		if err := q.take(ctx); err != nil || len(notes) != 0 {
			t.Errorf("a wait of 3 s: %v, notes %v", err, notes)
		}
	})
}

// Four console pages at the same time had 16 pages of events in memory.
func TestEventPagesInMemory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var running, most atomic.Int32
		a := &HTTPAPI{Token: "x", Client: &http.Client{Transport: tripFunc(func(*http.Request) (*http.Response, error) {
			most.Store(max(most.Load(), running.Add(1)))
			time.Sleep(time.Second)
			running.Add(-1)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})}}
		page := context.WithValue(t.Context(), eventPageKey{}, true)
		call := func(ctx context.Context) error {
			var out struct{}
			return a.Post(ctx, loggingAPI+"entries:list", map[string]any{}, &out)
		}
		start := time.Now()
		var wg sync.WaitGroup
		for range 2 * maxEventPages {
			wg.Go(func() {
				if err := call(page); err != nil {
					t.Error(err)
				}
			})
		}
		time.Sleep(time.Millisecond)
		// A closed page does not wait, and a small read needs no slot.
		ctx, cancel := context.WithTimeout(page, 10*time.Millisecond)
		defer cancel()
		if err := call(ctx); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != 11*time.Millisecond {
			t.Errorf("no free slot: %v after %s", err, time.Since(start))
		}
		if err := call(t.Context()); err != nil || time.Since(start) != 1011*time.Millisecond {
			t.Errorf("a small read: %v after %s", err, time.Since(start))
		}
		wg.Wait()
		if d := time.Since(start); d != 2*time.Second {
			t.Errorf("all pages after %s, want 2s", d)
		}
		if m := most.Load(); m != maxEventPages+1 {
			t.Errorf("%d calls at the same time, want %d and the small one", m, maxEventPages)
		}
	})
}

func TestAnswerCutByTimeLimit(t *testing.T) {
	a := &HTTPAPI{Token: "x", Client: &http.Client{Transport: tripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(io.MultiReader(strings.NewReader(`{"entries":[`), errReader{context.DeadlineExceeded}))}, nil
	})}}
	var out struct{}
	if err := a.Post(t.Context(), loggingAPI+"entries:list", map[string]any{}, &out); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%v", err)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }
