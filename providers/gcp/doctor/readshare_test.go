// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jobvm/cli/internal/events"
)

func readShare(ctx context.Context, l API, o Origin, limit int) (ids []string, err error) {
	since := time.Now().AddDate(0, 0, -1)
	_, err = readShared(ctx, l, proj, func(o Origin) string { return EventFilter(o, "jobvm", since, "") }, func() Origin { return o }, since, limit, "reads",
		eventLineParser(func(r events.Record) error {
			ids = append(ids, r.JobID)
			return nil
		}))
	return ids, err
}

// TestReadSharedSame: each line comes one time and in the order of time, also
// with many lines of one time, with a limit, and with calls that end in any order.
func TestReadSharedSame(t *testing.T) {
	for seed := range uint64(60) {
		synctest.Test(t, func(t *testing.T) {
			n := []int{0, 1, 40, 700, 3000, 9000}[seed%6]
			limit := []int{100000, 300, 2500}[seed/6%3]
			l := &timeLogs{lines: clockLogs(seed, n), cap: []int{200, 37}[seed%2], took: time.Second}
			l.err = func(_ string, call int) error {
				time.Sleep(time.Duration(uint64(call)*7919%(seed+2)) * 300 * time.Millisecond)
				return nil
			}
			at := map[string]time.Time{}
			for _, x := range l.lines {
				at[x.id] = x.at
			}
			got, err := readShare(t.Context(), l, Origin{}, limit)
			if err != nil || len(got) != min(n, limit) {
				t.Fatalf("seed %d: %d lines, want %d, %v", seed, len(got), min(n, limit), err)
			}
			for i, id := range got {
				if !at[id].Equal(l.lines[i].at) { // lines of one time have no order
					t.Fatalf("seed %d: line %d has the time %s, want %s", seed, i, at[id], l.lines[i].at)
				}
			}
			slices.Sort(got)
			if len(slices.Compact(got)) != min(n, limit) {
				t.Errorf("seed %d: a line comes two times", seed)
			}
		})
	}
}

// TestReadSharedNewer: the clock of Cloud Logging can be ahead. The lines that
// are newer than the start of the read can have more than one page.
func TestReadSharedNewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &timeLogs{cap: 1000, took: time.Second}
		for i := range 1240 {
			l.lines = append(l.lines, timeLine{at: time.Now().Add(time.Duration(1200-i) * time.Millisecond), id: fmt.Sprint(i)})
		}
		f := &foreignLogs{timeLogs: timeLogs{lines: l.lines, cap: 1000}}
		if got, err := readShare(t.Context(), f, Origin{Token: "value"}, 100000); err != nil || len(got) != 1240 {
			t.Errorf("%d of 1240 lines, %v", len(got), err)
		}
	})
}

// TestReadSharedRandom compares with one chain of pages: bursts, lines of one
// time, lines that are newer than the start, false lines and limits.
func TestReadSharedRandom(t *testing.T) {
	for seed := range uint64(30) {
		synctest.Test(t, func(t *testing.T) {
			rnd := rand.New(rand.NewPCG(seed, 3))
			l := &foreignLogs{timeLogs: timeLogs{cap: []int{50, 200, 1000}[rnd.IntN(3)], took: time.Second}, foreign: map[string]bool{}}
			burst, shape := time.Duration(rnd.Int64N(int64(23*time.Hour))), rnd.IntN(4)
			for i := range rnd.IntN(4000) {
				ago := time.Duration(rnd.Int64N(int64(24*time.Hour - time.Minute)))
				switch {
				case shape == 1 && i%10 > 0:
					ago = burst + ago/1440
				case shape == 2 && i%2 > 0:
					ago = burst
				case shape == 3:
					ago = ago/7200 - 6*time.Second // the half is newer
				}
				x := timeLine{at: time.Now().Add(-ago), id: fmt.Sprint(i)}
				l.lines, l.foreign[x.id] = append(l.lines, x), seed%3 == 0 && rnd.IntN(4) == 0
			}
			slices.SortStableFunc(l.lines, func(a, b timeLine) int { return b.at.Compare(a.at) })
			o, limit := Origin{Token: "value"}, []int{100000, 1 + rnd.IntN(3000)}[rnd.IntN(2)]
			l.err = func(_ string, call int) error {
				time.Sleep(time.Duration(uint64(call)*7919%(seed%9+2)) * 300 * time.Millisecond)
				return nil
			}
			since := time.Now().AddDate(0, 0, -1)
			got, err := readShare(t.Context(), l, o, limit)
			if err != nil {
				t.Fatal(err)
			}
			want, err := ReadLogs(t.Context(), l, proj, EventFilter(o, "jobvm", since, ""), limit)
			if err != nil || len(got) != len(want) {
				t.Fatalf("seed %d: %d lines, want %d, %v", seed, len(got), len(want), err)
			}
			at, seen := map[string]time.Time{}, map[string]bool{}
			for _, x := range l.lines {
				at[x.id] = x.at
			}
			for i, id := range got { // lines of one time have no order
				if !at[id].Equal(want[i].Timestamp) || seen[id] || l.foreign[id] {
					t.Fatalf("seed %d: line %d is %s, want %s", seed, i, id, want[i].InsertID)
				}
				seen[id] = true
			}
		})
	}
}

// TestReadSharedCalls: 41 pages of lines, half of them in one tenth of the time,
// need few more than 41 calls, and not the time of a long chain. The limit of
// the CLI is cliCallsBulk.
func TestReadSharedCalls(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &timeLogs{cap: 200, took: time.Second}
		for i := range 8200 {
			at := 4000 + 2*i // seconds before now
			if i >= 4100 {
				at = 12200 + 17*(i-4100)
			}
			l.lines = append(l.lines, timeLine{at: time.Now().Add(-time.Duration(at) * time.Second), id: fmt.Sprint(i)})
		}
		start := time.Now()
		got, err := readShare(t.Context(), l, Origin{}, 100000)
		if took := time.Since(start); err != nil || len(got) != 8200 || l.calls > 52 || took > 16*time.Second {
			t.Errorf("%d lines, %d calls, %s, %v", len(got), l.calls, took, err)
		}
	})
}

// TestReadSharedOrigin: a line that the controller did not write is not in the
// result, and an error gives no lines.
func TestReadSharedOrigin(t *testing.T) {
	for _, foreign := range []int{0, 1, 3000} {
		synctest.Test(t, func(t *testing.T) {
			l := &foreignLogs{timeLogs: timeLogs{lines: clockLogs(4, 1000+foreign), cap: 200, took: time.Second}, foreign: map[string]bool{}}
			for i, x := range l.lines {
				l.foreign[x.id] = foreign == 1 && i == 500 || foreign > 1 && i%4 != 0
			}
			got, err := readShare(t.Context(), l, Origin{Token: "value"}, 100000)
			if err != nil || len(got) != 1000 || slices.ContainsFunc(got, func(id string) bool { return l.foreign[id] }) {
				t.Errorf("%d false lines: %d lines, %v", foreign, len(got), err)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		l := &timeLogs{lines: clockLogs(7, 3000), cap: 200, took: time.Second}
		l.err = func(_ string, call int) error {
			if call == 9 {
				return errors.New("no")
			}
			return nil
		}
		if got, err := readShare(t.Context(), l, Origin{}, 100000); err == nil || len(got) != 0 {
			t.Errorf("%d lines, %v", len(got), err)
		}
	})
}

type answer string

func (a answer) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(a)))}, nil
}

// TestPageStream: the CLI reads a page as a stream. It gives the same lines, and
// an answer that ends at any earlier place is an error.
func TestPageStream(t *testing.T) {
	const line = `{"insertId":"a","timestamp":"2026-12-25T10:00:00Z","x":[1,{"y":2}],"jsonPayload":{"jobvm_event":1,"event":"e","job_id":"7","details":{"phases_ms":{"a":1},"health":{"v":1,"job":{"n":3},"steps":[1]},"other":1}}}`
	full := `{"entries":[` + line + `,` + strings.Replace(line, `"7"`, `"8"`, 1) + `],"more":{"a":[]},"nextPageToken":"t"}`
	read := func(a string, readers int) (ids []string, det []map[string]any, next string, err error) {
		p := eventPage{Entries: eventLines{keep: []string{"phases_ms", "health.v", "health.job", "health.none", "none.v"}, parse: eventLineParser(func(r events.Record) error {
			ids, det = append(ids, r.JobID), append(det, r.Details)
			return nil
		})}}
		api := &HTTPAPI{Client: &http.Client{Transport: answer(a)}, readers: readers}
		err = api.Post(t.Context(), loggingAPI+"entries:list", map[string]any{}, &p)
		for _, l := range p.Entries.lines {
			_ = l.give()
		}
		return ids, det, p.Next, err
	}
	var want map[string]any
	_ = json.Unmarshal([]byte(`{"phases_ms":{"a":1},"health":{"v":1,"job":{"n":3}}}`), &want)
	for readers := range 2 {
		ids, det, next, err := read(full, readers)
		if err != nil || !slices.Equal(ids, []string{"7", "8"}) || next != "t" || !reflect.DeepEqual(det[1], want) {
			t.Errorf("readers %d: %v, %v, %q, %v", readers, ids, det, next, err)
		}
		for _, a := range []string{`{}`, `{"entries":null}`, `{"entries":[]}`} {
			if ids, _, next, err := read(a, readers); err != nil || len(ids) != 0 || next != "" {
				t.Errorf("%s: %v, %v", a, ids, err)
			}
		}
	}
	for i := range len(full) {
		if _, _, _, err := read(full[:i], 1); err == nil {
			t.Fatalf("no error after %d of %d bytes", i, len(full))
		}
	}
}
