// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jobvm/cli/provider"
)

// readStore counts the reads of a store.
type readStore struct {
	provider.StateStore
	mu    sync.Mutex
	reads int
}

func (s *readStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.reads++
	s.mu.Unlock()
	return s.StateStore.Get(ctx, key)
}

// listStore is a readStore that can list its keys.
type listStore struct {
	readStore
	keys  []string
	err   error
	lists int
}

func (s *listStore) ListKeys(_ context.Context, prefix string) ([]string, error) {
	s.lists++
	var out []string
	for _, k := range s.keys {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out, s.err
}

// The report from one list call and the reads of the keys that exist is
// the same as the report from the reads of all keys: for shard keys, lane
// keys, a month with no job and the keys of another environment.
func TestReportFromList(t *testing.T) {
	mem := &provider.MemState{}
	var keys []string
	put := func(key, value string) {
		t.Helper()
		if err := mem.Put(ctx, key, []byte(value), ""); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	c := &Counter{Store: mem, Env: "production"}
	for i := range 20 {
		put(c.ShardKey("2026-12", i), fmt.Sprintf(`{"jobs":%d,"kinds":{"vm":%d}}`, i+1, i+1))
	}
	put("usage/production/2026-12/l03", `{"jobs":7,"kinds":{"pool":7}}`)
	put("usage/production/2026-12/o03", `{"t":1,"k":2}`)
	put("usage/production/2026-12/warned", `{}`)
	put("usage/production/2026-10/31", `{"jobs":900,"kinds":{"vm":900}}`)
	put("usage/production/2025-11/00", `{"jobs":5000}`) // before the 13 months
	put("usage/production-2/2026-12/00", `{"jobs":4000}`)

	all := &readStore{StateStore: mem}
	want, err := BuildReport(ctx, all, "production", 1000, 13, now)
	if err != nil || want.Jobs != 217 || want.Peak.Jobs != 900 || all.reads != 13*64 {
		t.Fatalf("read of all keys: %+v %v, %d reads", want, err, all.reads)
	}
	st := &listStore{readStore: readStore{StateStore: mem}, keys: keys}
	got, err := BuildReport(ctx, st, "production", 1000, 13, now)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("from the list:\n%+v %v\nwant\n%+v", got, err, want)
	}
	if st.lists != 1 || st.reads != 22 {
		t.Errorf("%d list calls and %d reads, want 1 and 22", st.lists, st.reads)
	}

	// No right to list: the report reads all keys, as before.
	st = &listStore{readStore: readStore{StateStore: mem}, err: errors.New("HTTP 403")}
	got, err = BuildReport(ctx, st, "production", 1000, 13, now)
	if err != nil || !reflect.DeepEqual(got, want) || st.reads != 13*64 {
		t.Errorf("no list right: %+v %v, %d reads", got, err, st.reads)
	}
}

// slowStore answers each read after 1 s.
type slowStore struct{ provider.StateStore }

func (s slowStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	time.Sleep(time.Second)
	return s.StateStore.Get(ctx, key)
}

// A report reads 32 keys at the same time: 2 s for the 64 keys of a month.
// The controller (ReadMonth) stays at 8.
func TestReportReadsInParallel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st := slowStore{&provider.MemState{}}
		start := time.Now()
		if _, err := BuildReport(context.Background(), st, "production", 0, 3, start); err != nil || time.Since(start) != 6*time.Second {
			t.Errorf("report: %v, %s, want 6s", err, time.Since(start))
		}
		start = time.Now()
		if _, err := ReadMonth(context.Background(), st, "production", "2026-12"); err != nil || time.Since(start) != 8*time.Second {
			t.Errorf("month: %v, %s, want 8s", err, time.Since(start))
		}
	})
}

// goneStore gives no value for a key for the first n reads of this key.
type goneStore struct {
	listStore
	gone map[string]int
}

func (s *goneStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	b, v, err := s.listStore.Get(ctx, key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone[key] > 0 {
		s.gone[key]--
		return nil, "", nil
	}
	return b, v, err
}

// A key that the list has, but that the read does not find: the report
// reads it one time more, and then says that the count is incomplete.
func TestReportListedKeyNotFound(t *testing.T) {
	mem := &provider.MemState{}
	keys := []string{"usage/production/2026-12/00", "usage/production/2026-12/l03", "usage/production/2026-11/05"}
	for i, k := range keys {
		if err := mem.Put(ctx, k, fmt.Appendf(nil, `{"jobs":%d}`, []int{190, 10, 7}[i]), ""); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	report := func(gone map[string]int) (Report, *goneStore, string) {
		t.Helper()
		st := &goneStore{listStore{readStore: readStore{StateStore: mem}, keys: keys}, gone}
		r, err := BuildReport(ctx, st, "production", 1000, 2, now)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return r, st, string(b)
	}

	// The second read finds it.
	r, st, js := report(map[string]int{keys[1]: 1})
	if r.Jobs != 200 || st.reads != 4 || strings.Contains(js, "not_found") || strings.Contains(r.Summary(), "incomplete") {
		t.Errorf("found at the second read: %d reads, %s, %s", st.reads, r.Summary(), js)
	}

	// Never found: no third read.
	r, st, js = report(map[string]int{keys[1]: 9, keys[2]: 9})
	if r.Jobs != 190 || st.reads != 5 {
		t.Errorf("not found: %d jobs, %d reads, want 190 and 5", r.Jobs, st.reads)
	}
	if want := "190 of 1000 jobs in 2026-12 (UTC): 19.0% of the limit; the count is incomplete for 2026-12, 2026-11"; r.Summary() != want {
		t.Errorf("summary %q, want %q", r.Summary(), want)
	}
	// 1 in each month and in the peak month, 2 in the report.
	if !strings.Contains(js, `"counts_not_found":2`) || strings.Count(js, `"counts_not_found":1`) != 3 {
		t.Errorf("json %s", js)
	}
	lines := strings.Join(r.Lines(2, "job_limit_monthly"), "\n")
	for _, w := range []string{"2026-12: 190 jobs (incomplete)", "2026-11: 0 jobs (incomplete)", "2 job counts are in the list of the state store, but the read did not find them"} {
		if !strings.Contains(lines, w) {
			t.Errorf("no %q in:\n%s", w, lines)
		}
	}

	// Only an old month.
	if r, _, _ = report(map[string]int{keys[2]: 9}); !strings.HasSuffix(r.Summary(), "; the count is incomplete for 2026-11") {
		t.Errorf("old month: summary %q", r.Summary())
	}
}
