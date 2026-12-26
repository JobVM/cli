// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/pages"
)

func readFast(ctx context.Context, l API, o Origin, limit int, newest bool) (ids []string, err error) {
	rs, err := ReadRepoEventsFast(ctx, l, func() Origin { return o }, proj, "jobvm", time.Now().AddDate(0, 0, -1), "job.timeline", nil, false, newest, limit, "phases_ms")
	for _, r := range rs {
		ids = append(ids, r.JobID)
	}
	return ids, err
}

// clockLogs are random lines of the last day before the clock of the test.
func clockLogs(seed uint64, n int) []timeLine {
	ls := randomLogs(rand.New(rand.NewPCG(seed, 1)), n)
	for i := range ls {
		ls[i].at = ls[i].at.Add(time.Since(now))
	}
	return ls
}

// TestReadPartsSame: the parts give each line one time, also with many lines of
// one time and with a limit.
func TestReadPartsSame(t *testing.T) {
	for seed := range uint64(40) {
		synctest.Test(t, func(t *testing.T) {
			n := []int{0, 1, 40, 700, 3000}[seed%5]
			limit := []int{100000, 300}[seed%2]
			l := &timeLogs{lines: clockLogs(seed, n), cap: 200, took: time.Second}
			got, err := readFast(t.Context(), l, Origin{}, limit, seed >= 10)
			if limit == 300 { // lines of one time have no order
				if err != nil || len(got) != min(n, limit) {
					t.Errorf("seed %d: %d lines, want %d, %v", seed, len(got), min(n, limit), err)
				}
				return
			}
			want := idsOf(l.lines)
			slices.Sort(got)
			slices.Sort(want)
			if err != nil || !slices.Equal(got, want) {
				t.Errorf("seed %d: %d lines, want %d, %v", seed, len(got), len(want), err)
			}
		})
	}
}

// TestReadPartsTime: a small install needs one call for each part and the time
// of one call. A busy one needs the time of a few calls.
func TestReadPartsTime(t *testing.T) {
	for _, c := range []struct{ lines, calls, seconds int }{{40, 4, 1}, {4000, 40, 8}} {
		synctest.Test(t, func(t *testing.T) {
			l := &timeLogs{lines: clockLogs(3, c.lines), cap: 200, took: time.Second}
			start := time.Now()
			if _, err := readFast(t.Context(), l, Origin{}, 100000, false); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); l.calls > c.calls || took > time.Duration(c.seconds)*time.Second {
				t.Errorf("%d lines: %d calls, %s", c.lines, l.calls, took)
			}
		})
	}
}

// foreignLogs has the lines of timeLogs, with the value of the controller but
// for the lines in foreign.
type foreignLogs struct {
	timeLogs
	foreign map[string]bool
}

func (l *foreignLogs) Post(ctx context.Context, u string, in, out any) error {
	from := &l.timeLogs
	if strings.Contains(in.(map[string]any)["filter"].(string), events.OriginField) {
		from = &timeLogs{cap: l.cap, took: l.took} // the pages have only the lines of the filter
		for _, x := range l.lines {
			if !l.foreign[x.id] {
				from.lines = append(from.lines, x)
			}
		}
		defer func() { l.mu.Lock(); l.calls++; l.mu.Unlock() }()
	}
	var page struct {
		Entries []map[string]any `json:"entries"`
		Next    string           `json:"nextPageToken,omitempty"`
	}
	if err := from.Post(ctx, u, in, &page); err != nil {
		return err
	}
	for _, e := range page.Entries {
		if !l.foreign[e["insertId"].(string)] {
			e["jsonPayload"].(map[string]any)[events.OriginField] = "value"
		}
	}
	b, _ := json.Marshal(page)
	return json.Unmarshal(b, out)
}

// TestReadPartsOrigin: a line that the controller did not write is not in the
// result.
func TestReadPartsOrigin(t *testing.T) {
	for _, foreign := range []int{0, 1, 50} {
		synctest.Test(t, func(t *testing.T) {
			l := &foreignLogs{timeLogs: timeLogs{lines: clockLogs(4, 100), cap: 1000}, foreign: map[string]bool{}}
			for _, x := range l.lines[:foreign] {
				l.foreign[x.id] = true
			}
			got, err := readFast(t.Context(), l, Origin{Token: "value"}, 1000, false)
			if err != nil || len(got) != 100-foreign || slices.ContainsFunc(got, func(id string) bool { return l.foreign[id] }) {
				t.Errorf("%d false lines: %d lines, %v", foreign, len(got), err)
			}
		})
	}
}

// TestReadPartsManyFalse: many false lines, for example of job code, use at
// most the first page of each part. The result is complete, and no call after
// it reads them.
func TestReadPartsManyFalse(t *testing.T) {
	for _, c := range []struct{ foreign, calls int }{{1, 16}, {3000, 20}, {12000, 20}} {
		for _, newest := range []bool{false, true} {
			synctest.Test(t, func(t *testing.T) {
				l := &foreignLogs{timeLogs: timeLogs{lines: clockLogs(4, 1000+c.foreign), cap: 200, took: time.Second}, foreign: map[string]bool{}}
				for i, x := range l.lines { // the good ones between them
					l.foreign[x.id] = c.foreign == 1 && i == 500 || c.foreign > 1 && i%(1+c.foreign/1000) != 0
				}
				got, err := readFast(t.Context(), l, Origin{Token: "value"}, 1500, newest)
				if err != nil || len(got) != 1000 || slices.ContainsFunc(got, func(id string) bool { return l.foreign[id] }) || l.calls > c.calls {
					t.Errorf("%d false lines, newest %v: %d of 1000 lines in %d calls, %v", c.foreign, newest, len(got), l.calls, err)
				}
			})
		}
	}
}

// TestReadPartsCalls: the read of the newest lines needs few more calls than
// the read with one chain of pages.
func TestReadPartsCalls(t *testing.T) {
	for _, n := range []int{150, 300, 1000, 5000} {
		calls := [2]int{}
		for i := range calls {
			synctest.Test(t, func(t *testing.T) {
				l := &timeLogs{lines: clockLogs(4, n), cap: 200, took: time.Second}
				var err error
				if i == 0 {
					_, err = ReadRepoEvents(t.Context(), l, Origin{}, proj, "jobvm", time.Now().AddDate(0, 0, -1), "job.timeline", nil, false, 50000)
				} else {
					_, err = readFast(t.Context(), l, Origin{}, 50000, true)
				}
				if err != nil {
					t.Error(err)
				}
				calls[i] = l.calls
			})
		}
		if calls[1] > calls[0]+3 {
			t.Errorf("%d lines: %d calls, the other reader needs %d", n, calls[1], calls[0])
		}
	}
}

// TestReadPartsQuota: with a full read quota and a short wait, the read ends
// soon and gives the newest lines without a hole.
func TestReadPartsQuota(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := &timeLogs{lines: clockLogs(5, 20000), cap: 200, took: time.Second}
		l.err = func(_ string, call int) error {
			if call > 45 {
				return &HTTPError{Code: 429, Msg: "quota"}
			}
			return nil
		}
		start := time.Now()
		got, err := readFast(core.WithShortWait(t.Context(), 10*time.Second), l, Origin{}, 100000, true)
		if took := time.Since(start); !errors.Is(err, core.ErrReadQuota) || took > 40*time.Second {
			t.Errorf("%v after %s", err, took)
		}
		if len(got) < 4000 { // of at most 9000 in 45 pages
			t.Fatalf("%d lines", len(got))
		}
		at := map[string]time.Time{}
		for _, x := range l.lines {
			at[x.id] = x.at
		}
		oldest, newer := at[got[len(got)-1]], 0
		for _, x := range l.lines {
			if x.at.After(oldest) {
				newer++
			}
		}
		if newer > len(got) {
			t.Errorf("%d lines are newer than the oldest one, and the result has %d", newer, len(got))
		}
	})
}

// loopAPI gives a next page to each read and never ends the list.
type loopAPI struct {
	tokens []string
	calls  int
}

func (l *loopAPI) Get(_ context.Context, _ string, out any) error {
	l.calls++
	return json.Unmarshal([]byte(`{"nextPageToken":"`+l.tokens[l.calls%len(l.tokens)]+`"}`), out)
}

func (l *loopAPI) Post(ctx context.Context, u string, _, out any) error { return l.Get(ctx, u, out) }

// TestListsNoEnd: a list with a repeated page token stops after some calls. It
// is an error, not a short list.
func TestListsNoEnd(t *testing.T) {
	ctx := t.Context()
	f := &Facts{Project: proj, Region: reg, Name: "jobvm"}
	for name, read := range map[string]func(API) error{
		"revisions": func(a API) error { _, err := readOriginSettings(ctx, a, f); return err },
		"tasks":     func(a API) error { _, err := ListTasks(ctx, a, "q"); return err },
		"instances": func(a API) error { _, _, err := ListRunners(ctx, a, proj, reg); return err },
		"services":  func(a API) error { _, err := listServices(ctx, a, proj, reg); return err },
		"jobs":      func(a API) error { _, err := listJobs(ctx, a, proj, reg); return err },
		"regions":   func(a API) error { _, _, err := ListAllServices(ctx, a, proj); return err },
		"accounts":  func(a API) error { _, err := installAccounts(ctx, a, proj); return err },
		"state keys": func(a API) error {
			_, err := listStateKeys(ctx, a, storageAPI, "b", "state/", "x")
			return err
		},
		"APIs":        func(a API) error { _, err := (&APIEnabler{API: a, Project: proj}).Off(ctx, []string{"x"}); return err },
		"preferences": func(a API) error { _, err := ListQuotaPrefs(ctx, a, proj); return err },
		"log lines":   func(a API) error { _, err := ReadLogs(ctx, a, proj, "f", 100); return err },
		"events": func(a API) error {
			_, err := ReadRepoEventsFast(ctx, a, func() Origin { return Origin{} }, proj, "jobvm", time.Now().Add(-time.Hour), "", nil, false, false, 100)
			return err
		},
	} {
		l := &loopAPI{tokens: []string{"a", "b"}}
		if name == "events" { // its parts share the counter
			l.tokens = l.tokens[:1]
		}
		if err := read(lockAPI(l)); !errors.Is(err, pages.ErrIncomplete) || l.calls > 12 {
			t.Errorf("%s: %d calls, %v", name, l.calls, err)
		}
	}
}

type lockedAPI struct {
	mu sync.Mutex
	API
}

func lockAPI(a API) API { return &lockedAPI{API: a} }

func (l *lockedAPI) Get(ctx context.Context, u string, out any) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.API.Get(ctx, u, out)
}

func (l *lockedAPI) Post(ctx context.Context, u string, in, out any) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.API.Post(ctx, u, in, out)
}
