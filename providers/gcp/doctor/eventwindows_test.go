// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// timeLogs is a Cloud Logging with a time for each line. It obeys the
// timestamp parts of the filter and the page token, gives at most cap
// lines in a page, and starts each later page with the last line of the
// page before.
type timeLogs struct {
	lines []timeLine // the newest first
	cap   int
	took  time.Duration
	err   func(filter string, call int) error

	mu                   sync.Mutex
	calls, running, most int
	filters              []string
}

type timeLine struct {
	at time.Time
	id string
}

var reTime = regexp.MustCompile(`timestamp(>=|<=|<)"([^"]+)"`)

func (l *timeLogs) Get(context.Context, string, any) error { return errors.New("no GET") }

func (l *timeLogs) Post(ctx context.Context, _ string, in, out any) error {
	body := in.(map[string]any)
	filter := body["filter"].(string)
	l.mu.Lock()
	l.calls++
	call := l.calls
	l.running++
	l.most = max(l.most, l.running)
	l.filters = append(l.filters, filter)
	l.mu.Unlock()
	defer func() { l.mu.Lock(); l.running--; l.mu.Unlock() }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(l.took):
	}
	if l.err != nil {
		if err := l.err(filter, call); err != nil {
			return err
		}
	}
	// The limits of the filter, read one time: there can be 20,000 lines.
	type limit struct {
		op string
		at time.Time
	}
	var limits []limit
	for _, m := range reTime.FindAllStringSubmatch(filter, -1) {
		b, err := time.Parse(time.RFC3339Nano, m[2])
		if err != nil {
			return err
		}
		limits = append(limits, limit{m[1], b})
	}
	var match []timeLine
	for _, x := range l.lines {
		ok := true
		for _, m := range limits {
			c := x.at.Compare(m.at)
			ok = ok && (m.op == ">=" && c >= 0 || m.op == "<=" && c <= 0 || m.op == "<" && c < 0)
		}
		if ok {
			match = append(match, x)
		}
	}
	from := 0
	if tok, ok := body["pageToken"].(string); ok {
		fmt.Sscan(tok, &from)
	}
	to := min(from+min(body["pageSize"].(int), l.cap), len(match))
	var es []map[string]any
	for _, x := range match[from:to] {
		es = append(es, map[string]any{"timestamp": x.at.Format(time.RFC3339Nano), "logName": "l", "insertId": x.id,
			"jsonPayload": map[string]any{"jobvm_event": 1, "event": "job.timeline", "job_id": x.id, "details": map[string]any{"phases_ms": map[string]any{"job": 1000}, "profile": "big"}}})
	}
	ans := map[string]any{"entries": es}
	if to < len(match) {
		ans["nextPageToken"] = fmt.Sprint(to - 1)
	}
	b, _ := json.Marshal(ans)
	return json.Unmarshal(b, out)
}

// randomLogs makes n lines in the 24 hours before now, the newest first.
// Many lines have the same time, and some have the time of a border of the
// windows.
func randomLogs(rnd *rand.Rand, n int) []timeLine {
	ls := make([]timeLine, n)
	for i := range ls {
		at := now.Add(-time.Duration(rnd.Int64N(int64(24 * time.Hour))))
		switch rnd.IntN(4) {
		case 0:
			at = at.Truncate(time.Hour)
		case 1:
			at = now.Add(-time.Duration(rnd.IntN(3)) * time.Minute) // a burst
		}
		ls[i] = timeLine{at: at, id: fmt.Sprintf("i%05d", i)}
	}
	slices.SortStableFunc(ls, func(a, b timeLine) int { return b.at.Compare(a.at) })
	return ls
}

func readWindows(ctx context.Context, l API, limit int) (ids []string, err error) {
	err = ReadEventsTogether(ctx, l, Origin{}, proj, "jobvm", now.Add(-24*time.Hour), "job.timeline", limit, []string{"phases_ms"}, func(r events.Record) error {
		ids = append(ids, r.JobID)
		return nil
	})
	return ids, err
}

func idsOf(ls []timeLine) []string {
	out := []string{}
	for _, l := range ls {
		out = append(out, l.id)
	}
	return out
}

// The windows give the lines of the one-after-the-other read: each line
// one time, in the same order, also at the borders and at the limit.
func TestReadEventsTogetherSame(t *testing.T) {
	for seed := range uint64(60) {
		synctest.Test(t, func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 1))
			l := &timeLogs{lines: randomLogs(rnd, rnd.IntN(400)), cap: 2 + rnd.IntN(40), took: time.Second}
			limit := 1 + rnd.IntN(500)
			if seed%2 == 0 {
				limit = 5000
			}
			var want []string
			err := ReadEventsEach(t.Context(), l, Origin{}, proj, "jobvm", now.Add(-24*time.Hour), time.Time{}, "job.timeline", limit, 1000, func(r events.Record) error {
				want = append(want, r.JobID)
				return nil
			})
			if err != nil || len(want) != min(limit, len(l.lines)) {
				t.Fatalf("seed %d: the control read has %d lines of %d: %v", seed, len(want), len(l.lines), err)
			}
			l.most = 0
			got, err := readWindows(t.Context(), l, limit)
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("seed %d: %d lines of %d, %v", seed, len(got), len(want), err)
			}
			if l.most > eventReaders {
				t.Errorf("seed %d: %d calls at the same time", seed, l.most)
			}
		})
	}
}

// A line exactly on each border is in one window only.
func TestReadEventsTogetherBorders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		since, end := now.Add(-24*time.Hour), now.Add(-time.Minute)
		step := end.Sub(since) / (readerWindows * eventReaders)
		ls := []timeLine{{now, "n0"}, {end, "e0"}, {end, "e1"}, {end, "e2"}}
		for i := 1; i <= (readerWindows * eventReaders); i++ {
			at := end.Add(-time.Duration(i) * step)
			ls = append(ls, timeLine{at.Add(1), fmt.Sprint("a", i)}, timeLine{at, fmt.Sprint("b", i)}, timeLine{at.Add(-1), fmt.Sprint("c", i)})
		}
		ls = ls[:len(ls)-1] // the last one is before since
		l := &timeLogs{lines: ls, cap: 2}
		got, err := readWindows(t.Context(), l, 5000)
		if err != nil || !slices.Equal(got, idsOf(ls)) {
			t.Errorf("%v\n got %v\nwant %v", err, got, idsOf(ls))
		}
	})
}

// The borders of windows of different lengths. The first read shows the
// borders, the second one has lines on and around each of them.
func TestReadEventsTogetherLongWindows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit = 200
		ls := []timeLine{{now, "n0"}, {now.Add(-time.Minute), "e0"}, {now.Add(-time.Minute), "e1"}}
		l := &timeLogs{lines: ls, cap: 2}
		if _, err := readWindows(t.Context(), l, limit); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, f := range l.filters {
			if _, b, ok := strings.Cut(f, ` AND timestamp>="`); ok {
				if _, b, ok = strings.Cut(b, ` AND timestamp>="`); !ok {
					continue // the start of the period only
				}
				at, err := time.Parse(time.RFC3339Nano, strings.TrimSuffix(b, `"`))
				if err != nil {
					t.Fatal(err)
				}
				n++
				ls = append(ls, timeLine{at.Add(1), fmt.Sprint("a", n)}, timeLine{at, fmt.Sprint("b", n)}, timeLine{at.Add(-1), fmt.Sprint("c", n)})
			}
		}
		if n < 9 || n > 14 {
			t.Errorf("%d borders", n)
		}
		slices.SortStableFunc(ls, func(a, b timeLine) int { return b.at.Compare(a.at) })
		l = &timeLogs{lines: ls, cap: 2}
		got, err := readWindows(t.Context(), l, limit)
		if err != nil || !slices.Equal(got, idsOf(ls)) {
			t.Errorf("%v\n got %v\nwant %v", err, got, idsOf(ls))
		}
	})
}

// A small install needs one call, as before. A busy one needs a third of
// the time or less, and few calls more.
func TestReadEventsTogetherCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &timeLogs{lines: randomLogs(rand.New(rand.NewPCG(1, 1)), 100), cap: 220, took: 3 * time.Second}
		if got, err := readWindows(t.Context(), l, 5000); err != nil || len(got) != 100 || l.calls != 1 {
			t.Errorf("%d lines, %d calls, %v", len(got), l.calls, err)
		}
		var even []timeLine
		for i := range 5000 {
			even = append(even, timeLine{now.Add(-time.Duration(i) * 17 * time.Second), fmt.Sprint(i)})
		}
		l = &timeLogs{lines: even, cap: 220, took: 3 * time.Second}
		start := time.Now()
		got, err := readWindows(t.Context(), l, 5000)
		if took := time.Since(start); err != nil || len(got) != 5000 || l.calls > 23+(readerWindows*eventReaders) || took > 27*time.Second {
			t.Errorf("%d lines, %d calls in %s, %v", len(got), l.calls, took, err)
		}
	})
}

// 30 days of a busy install, of which the newest day has all lines that
// count: the read is as fast as for one day.
func TestReadEventsTogetherLongPeriod(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var even []timeLine
		for i := range 20000 {
			even = append(even, timeLine{now.Add(-time.Duration(i) * 17 * time.Second), fmt.Sprint(i)})
		}
		l := &timeLogs{lines: even, cap: 220, took: 3 * time.Second}
		start, n := time.Now(), 0
		err := ReadEventsTogether(t.Context(), l, Origin{}, proj, "jobvm", now.Add(-30*24*time.Hour), "", 5000, nil, func(r events.Record) error {
			if r.JobID != fmt.Sprint(n) {
				t.Errorf("event %d is %s", n, r.JobID)
			}
			n++
			return nil
		})
		if took := time.Since(start); err != nil || n != 5000 || took > 30*time.Second || l.calls > 40 {
			t.Errorf("%d events, %d calls in %s, %v", n, l.calls, took, err)
		}
	})
}

// The time limit and an error keep the newest lines without a hole.
func TestReadEventsTogetherPart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ls := randomLogs(rand.New(rand.NewPCG(2, 1)), 2000)
		all := idsOf(ls)
		l := &timeLogs{lines: ls, cap: 50, took: 3 * time.Second}
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		got, err := readWindows(ctx, l, 5000)
		if !errors.Is(err, context.DeadlineExceeded) || len(got) < 100 || !slices.Equal(got, all[:len(got)]) {
			t.Errorf("time limit: %d lines, %v", len(got), err)
		}
		// One older window has an error: the newer windows are complete.
		l = &timeLogs{lines: ls, cap: 50, took: time.Second, err: func(filter string, _ int) error {
			if strings.Contains(filter, "timestamp<") && !strings.Contains(filter, "timestamp<=") {
				return &HTTPError{Code: http.StatusForbidden, Msg: "no"}
			}
			return nil
		}}
		got, err = readWindows(t.Context(), l, 5000)
		var he *HTTPError
		if !errors.As(err, &he) || len(got) < 60 || len(got) == 2000 || !slices.Equal(got, all[:len(got)]) {
			t.Errorf("error of a window: %d lines, %v", len(got), err)
		}
		// Some HTTP 429 answers lose nothing.
		l = &timeLogs{lines: ls, cap: 200, took: time.Second, err: func(_ string, call int) error {
			if call%4 == 2 {
				return &HTTPError{Code: http.StatusTooManyRequests, Msg: "Quota exceeded"}
			}
			return nil
		}}
		if got, err = readWindows(t.Context(), l, 5000); err != nil || !slices.Equal(got, all) {
			t.Errorf("HTTP 429: %d lines, %v", len(got), err)
		}
	})
}

// bigLogs answers each call with one page of job.timeline lines of 30 KB,
// as text, like HTTPAPI. It writes the highest use of the heap.
type bigLogs struct {
	page []byte
	mu   sync.Mutex
	peak uint64
	left int
}

// A panic in the goroutine of a window, for example in the decode, is an
// error of the read. The newer events stay, and the read ends.
func TestReadEventsTogetherPanic(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ls := randomLogs(rand.New(rand.NewPCG(2, 1)), 2000)
		l := &timeLogs{lines: ls, cap: 50, took: time.Second, err: func(filter string, _ int) error {
			if strings.Contains(filter, "timestamp<") && !strings.Contains(filter, "timestamp<=") {
				panic("secret of an event")
			}
			return nil
		}}
		got, err := readWindows(t.Context(), l, 5000)
		if err == nil || !strings.Contains(err.Error(), "the read of a part of the log stopped: a fault in JobVM (panic: string)") || strings.Contains(err.Error(), "secret") {
			t.Errorf("error %v", err)
		}
		if len(got) < 60 || !slices.Equal(got, idsOf(ls)[:len(got)]) {
			t.Errorf("%d newer events, or a hole", len(got))
		}
	})
}

// panicAPI has a panic in each call.
type panicAPI struct{}

func (panicAPI) Get(context.Context, string, any) error       { panic("get") }
func (panicAPI) Post(context.Context, string, any, any) error { panic("post") }

// The Quotas page: each read has its own goroutine. The readers that wait
// for the same URL get the error too.
func TestQuotaReadPanic(t *testing.T) {
	need := &QuotaNeed{Demands: []Demand{{Key: QuotaKey{ID: "CPUS", Region: "us-central1"}}, {Key: QuotaKey{ID: "CPUS", Region: "us-east1"}}}}
	for _, api := range []API{panicAPI{}, ShareReads(panicAPI{}, 1)} {
		if _, err := (&QuotaReader{API: api, Project: "p1", Service: "s"}).Read(t.Context(), need); err == nil || !strings.Contains(err.Error(), "a fault in JobVM") {
			t.Errorf("%T: %v", api, err)
		}
	}
	s := ShareReads(panicAPI{}, 1)
	for _, e := range parallel(3, func(int) error { return s.Get(t.Context(), "u", nil) }) {
		if e == nil {
			t.Error("a reader of the same URL has no error")
		}
	}
	if _, _, err := ListAllServices(t.Context(), regionsThenPanic{}, "p1"); err == nil || !strings.Contains(err.Error(), "a fault in JobVM") {
		t.Errorf("services: %v", err)
	}
}

type regionsThenPanic struct{ panicAPI }

func (regionsThenPanic) Get(_ context.Context, url string, out any) error {
	if strings.Contains(url, "/services") || strings.Contains(url, "/jobs") {
		panic("get")
	}
	return json.Unmarshal([]byte(`{"locations":[{"locationId":"us-central1"},{"locationId":"us-east1"}]}`), out)
}

func (b *bigLogs) Get(context.Context, string, any) error { return errors.New("no GET") }

func (b *bigLogs) Post(ctx context.Context, _ string, _, out any) error {
	if ctx.Value(eventPageKey{}) == nil {
		return errors.New("the call takes no slot of pageSlots")
	}
	b.mu.Lock()
	b.left--
	left := b.left
	b.mu.Unlock()
	body := slices.Clone(b.page) // the answer in memory
	if left > 0 {
		body = fmt.Appendf(body, `,"nextPageToken":"t%d"`, left)
	}
	err := json.Unmarshal(append(body, '}'), out)
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	b.mu.Lock()
	b.peak = max(b.peak, m.HeapAlloc)
	b.mu.Unlock()
	return err
}

// 4 pages at one time and the events of the page stay far below the
// 512 MiB of the controller.
func TestReadEventsTogetherMemory(t *testing.T) {
	profile := map[string]any{}
	for k := range 900 {
		profile[fmt.Sprintf("detail_name_%03d", k)] = k * 1000
	}
	var es []map[string]any
	for i := range 220 {
		es = append(es, map[string]any{"timestamp": now.Add(-time.Duration(i) * time.Second), "logName": "l", // no insertId: each line is new
			"jsonPayload": map[string]any{"jobvm_event": 1, "event": "job.timeline", "job_id": fmt.Sprint(i), "details": map[string]any{"phases_ms": map[string]any{"job": 1000 + i}, "profile": profile}}})
	}
	b, _ := json.Marshal(map[string]any{"entries": es})
	l := &bigLogs{page: b[:len(b)-1], left: 24}
	runtime.GC()
	runtime.GC() // the second one frees the sync.Pool victims of earlier tests
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	var rs []events.Record
	err := ReadEventsTogether(t.Context(), l, Origin{}, proj, "jobvm", now.Add(-24*time.Hour), "", 5000, []string{"phases_ms"}, func(r events.Record) error {
		rs = append(rs, r)
		return nil
	})
	if err != nil || len(rs) != 5000 || len(rs[0].Details) != 1 {
		t.Fatalf("%d events, %v", len(rs), err)
	}
	peak := (int64(l.peak) - int64(m.HeapAlloc)) >> 20
	runtime.GC()
	var a runtime.MemStats
	runtime.ReadMemStats(&a)
	runtime.KeepAlive(rs)
	kept := (int64(a.HeapAlloc) - int64(m.HeapAlloc)) >> 20
	t.Logf("a page of %d KiB; highest heap %d MiB, the events hold %d MiB", len(b)>>10, peak, kept)
	if peak > 200 || kept > 20 {
		t.Errorf("highest heap %d MiB, the events hold %d MiB", peak, kept)
	}
}

// The details of the page are the same as with the full decode.
func TestEventLinesKeep(t *testing.T) {
	const line = `{"insertId":"a","timestamp":"2026-12-22T10:00:00.5Z","logName":"l","jsonPayload":{"jobvm_event":1,"event":"job.timeline","reason":"complete","job_id":"7","attempt":2,"spot":true,"duration_ms":1500,"details":{"phases_ms":{"job":1000,"boot":null},"profile":{"a":[1,2]},"conclusion":"success"}}}`
	read := func(keep []string) events.Record {
		var got events.Record
		p := eventPage{Entries: eventLines{keep: keep, parse: eventLineParser(func(r events.Record) error { got = r; return nil })}}
		if err := json.Unmarshal([]byte(`{"entries":[`+line+`,{"insertId":"b","textPayload":"no event"}],"nextPageToken":"n"}`), &p); err != nil {
			t.Fatal(err)
		}
		if ls := p.Entries.lines; len(ls) != 2 || ls[0].give == nil || ls[1].give != nil || p.Next != "n" {
			t.Fatalf("lines %+v", p)
		}
		if err := p.Entries.lines[0].give(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	var e LogEntry
	if err := json.Unmarshal([]byte(line), &e); err != nil {
		t.Fatal(err)
	}
	full, _ := events.FromFields(e.Timestamp, e.JSONPayload)
	if got := read(nil); fmt.Sprint(got) != fmt.Sprint(full) {
		t.Errorf("all details:\n got %v\nwant %v", got, full)
	}
	delete(full.Details, "profile")
	if got := read([]string{"phases_ms", "conclusion", "not there"}); fmt.Sprint(got) != fmt.Sprint(full) {
		t.Errorf("some details:\n got %v\nwant %v", got, full)
	}
	full.Details = nil
	if got := read([]string{}); fmt.Sprint(got) != fmt.Sprint(full) {
		t.Errorf("no details:\n got %v\nwant %v", got, full)
	}
}

// With a maximum just above one page and many lines with the same time, an
// event came two times: the read knew only the lines of the page before,
// and not the ones of the first page.
func TestReadEventsTogetherSmallRest(t *testing.T) {
	rnd := rand.New(rand.NewPCG(7, 7))
	for round := range 300 {
		ls := make([]timeLine, 60)
		for i := range ls {
			ls[i] = timeLine{at: now.Add(-time.Duration(rnd.IntN(6)) * time.Hour), id: fmt.Sprint(i)}
		}
		slices.SortStableFunc(ls, func(a, b timeLine) int { return b.at.Compare(a.at) })
		limit := 20 + 1 + rnd.IntN(8)
		l := &timeLogs{lines: ls, cap: 20}
		got, err := readWindows(t.Context(), l, limit)
		if want := idsOf(ls)[:limit]; err != nil || !slices.Equal(got, want) {
			t.Fatalf("round %d, at most %d: %v\ngot  %v\nwant %v", round, limit, err, got, want)
		}
	}
}
