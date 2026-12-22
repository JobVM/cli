// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package usage

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// downStore is a state store that fails while down is true.
type downStore struct {
	provider.MemState
	down  bool
	panic bool
}

func (s *downStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.down {
		return nil, "", errors.New("store down")
	}
	return s.MemState.Get(ctx, key)
}

func (s *downStore) Put(ctx context.Context, key string, b []byte, ver string) error {
	if s.panic {
		panic("store bug")
	}
	return s.MemState.Put(ctx, key, b, ver)
}

// TestCountRefuses: a count that is not in the store is Failed, with the
// error. The caller then does not report the job as counted.
func TestCountRefuses(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	var none *Counter
	for name, c := range map[string]*Counter{"nil": none, "no store": {}, "store down": {Store: &downStore{down: true}}, "store panic": {Store: &downStore{panic: true}}} {
		if out, err := c.Count(ctx, now, "j1", KindVM); out != Failed || err == nil {
			t.Errorf("%s: %q %v", name, out, err)
		}
	}
	c := &Counter{Store: &provider.MemState{}}
	if out, err := c.Count(ctx, now, "", KindVM); out != Failed || err == nil {
		t.Errorf("no job key: %q %v", out, err)
	}
	if JobKey(5, "x") != "j5" || JobKey(0, "x") != "rx" || JobKey(0, "") != "" {
		t.Errorf("job keys %q %q %q", JobKey(5, "x"), JobKey(0, "x"), JobKey(0, ""))
	}
}

// TestTotalCache: the total of this instance has its own counts at once.
// A count of another instance shows after the TTL. A read error is an
// error, and it does not stay in the cache.
func TestTotalCache(t *testing.T) {
	ctx := context.Background()
	st := &downStore{}
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	c, other := &Counter{Store: st, TTL: time.Minute}, &Counter{Store: st}
	total := func(at time.Time, want int64) {
		t.Helper()
		if n, err := c.Total(ctx, at); err != nil || n != want {
			t.Errorf("total at %v: %d %v; want %d", at, n, err, want)
		}
	}
	st.down = true
	if n, err := c.Total(ctx, now); err == nil {
		t.Errorf("store down: %d, no error", n)
	}
	st.down = false
	total(now, 0)
	for _, k := range []string{"j1", "j2", "j1"} { // j1 twice: one count
		if _, err := c.Count(ctx, now, k, KindVM); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Count(ctx, now.AddDate(0, -1, 0), "j3", KindVM); err != nil { // the last month
		t.Fatal(err)
	}
	total(now, 2)
	if _, err := other.Count(ctx, now, "j4", KindVM); err != nil {
		t.Fatal(err)
	}
	total(now.Add(59*time.Second), 2)
	total(now.Add(time.Minute), 3)
	total(now.AddDate(0, 1, 0), 0) // the next month
	c2 := &Counter{Store: st, TTL: -1}
	if _, err := c2.Total(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Count(ctx, now, "j5", KindVM); err != nil {
		t.Fatal(err)
	}
	if n, err := c2.Total(ctx, now); err != nil || n != 4 {
		t.Errorf("no cache: %d %v; want 4", n, err)
	}
}

// TestWarnOnceStoreDown: with the store down, this instance warns one
// time. The operator then still sees the limit.
func TestWarnOnceStoreDown(t *testing.T) {
	ctx := context.Background()
	c := &Counter{Store: &downStore{down: true}}
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	if first, err := c.WarnOnce(ctx, "80", now); !first || err == nil {
		t.Errorf("first call: %v %v; want a warning and the error", first, err)
	}
	if first, err := c.WarnOnce(ctx, "80", now); first || err != nil {
		t.Errorf("second call: %v %v; want no warning", first, err)
	}
	if first, _ := c.WarnOnce(ctx, "80", now.AddDate(0, 1, 0)); !first {
		t.Error("next month: no warning")
	}
}

// TestCountItemClaims: what a count does with a claim that it finds.
func TestCountItemClaims(t *testing.T) {
	now := time.Now()
	month := Month(now)
	fresh, old := claimToken(now), claimToken(now.Add(-2*claimLease))
	for _, c := range []struct {
		name string
		it   claimItem
		lane []string // the job keys of the lane of the claim
		want string
	}{
		{"done", claimItem{Done: 1}, nil, Duplicate},
		{"a count that runs now", claimItem{Claim: fresh, Lane: "lane/x"}, nil, Duplicate},
		{"a stopped count that wrote its lane", claimItem{Claim: old, Lane: "lane/x"}, []string{"j0", "j7"}, Duplicate},
		{"a stopped count that did not write its lane", claimItem{Claim: old, Lane: "lane/x"}, []string{"j0"}, Counted},
		{"a stopped count with no lane", claimItem{Claim: old}, nil, Counted},
		{"an empty value", claimItem{}, nil, Counted},
	} {
		st := &itemStore{}
		ctr := &Counter{Store: st}
		put := func(key string, v any) {
			b, _ := json.Marshal(v)
			if err := st.Put(context.Background(), key, b, ""); err != nil {
				t.Fatal(err)
			}
		}
		put(ctr.ItemKey(month, "j7"), c.it)
		if c.lane != nil {
			put(c.it.Lane, shardDoc{Recent: c.lane})
		}
		out, err := ctr.Count(context.Background(), now, "j7", KindVM)
		if err != nil || out != c.want {
			t.Errorf("%s: %q %v; want %q", c.name, out, err, c.want)
		}
		m, err := ReadMonth(context.Background(), st, "", month)
		if err != nil || c.want == Counted && m.Jobs != 1 {
			t.Errorf("%s: %d jobs %v", c.name, m.Jobs, err)
		}
	}
}

// TestReportRules: the levels, the peak month and the text of a report.
func TestReportRules(t *testing.T) {
	ctx := context.Background()
	st := &downStore{}
	c := &Counter{Store: st}
	now := time.Date(2026, 12, 31, 23, 30, 0, 0, time.FixedZone("west", -8*3600)) // 2027-01 in UTC
	add := func(at time.Time, from, n int) {
		for i := range n {
			if _, err := c.Count(ctx, at, JobKey(int64(from+i), ""), KindVM); err != nil {
				t.Fatal(err)
			}
		}
	}
	jan := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	add(jan, 1, 8)
	add(jan.AddDate(0, -1, 0), 100, 9)
	add(jan.AddDate(0, -2, 0), 200, 9)
	r, err := BuildReport(ctx, st, "", 10, 3, now)
	if err != nil {
		t.Fatal(err)
	}
	if r.Month != "2027-01" || r.Jobs != 8 || r.Percent != 80 || r.Level != LevelWarning || r.Peak.Month != "2026-12" || r.Tier != Tiers[0] || len(r.Months) != 3 {
		t.Errorf("report %+v", r)
	}
	if got, want := r.Lines(2, "S"), []string{"limit: 10 jobs per month (soft: it only warns)", "2027-01: 8 jobs", "2026-12: 9 jobs",
		"tier for the peak month 2026-12 (9 jobs): up to 50,000 jobs per month"}; !reflect.DeepEqual(got, want) {
		t.Errorf("lines %q; want %q", got, want)
	}
	for limit, level := range map[int64]string{0: LevelOK, 11: LevelOK, 8: LevelOver, 7: LevelOver} {
		if r, err := BuildReport(ctx, st, "", limit, 0, now); err != nil || r.Level != level || len(r.Months) != 1 {
			t.Errorf("limit %d: level %q, %d months, %v; want %q", limit, r.Level, len(r.Months), err, level)
		}
	}
	if r, _ := BuildReport(ctx, st, "", 0, 1, now); r.Lines(1, "S")[0] != "limit: none set (S = 0)" || r.Summary() != "8 jobs in 2027-01 (UTC); no limit set" {
		t.Errorf("no limit: %q, %q", r.Lines(1, "S"), r.Summary())
	}
	st.down = true
	if _, err := BuildReport(ctx, st, "", 10, 1, now); err == nil {
		t.Error("store down: no error")
	}
	for jobs, tier := range map[int64]int{0: 0, 50_000: 0, 50_001: 1, 500_000: 2, 500_001: 3} {
		if got := TierFor(jobs); got != Tiers[tier] {
			t.Errorf("%d jobs: %q", jobs, got.Name)
		}
	}
}

// TestMarkOfOldClaim: a slow count does not close the claim of another
// count. The other count can then still find that it did not end.
func TestMarkOfOldClaim(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	for own, done := range map[bool]bool{true: true, false: false} {
		st := &itemStore{}
		c := &Counter{Store: st}
		key := c.ItemKey(Month(now), "j7")
		open := claimToken(now)
		b, _ := json.Marshal(claimItem{Claim: open, Lane: "lane/x"})
		if err := st.Put(ctx, key, b, ""); err != nil {
			t.Fatal(err)
		}
		token := open
		if !own {
			token = claimToken(now.Add(-time.Hour))
		}
		c.mark(ctx, key, token, now.Add(-time.Hour))
		c.WaitMarks()
		b, _, _ = st.Get(ctx, key)
		var it claimItem
		if err := json.Unmarshal(b, &it); err != nil || (it.Done > 0) != done {
			t.Errorf("own claim %v: %s %v; want done %v", own, b, err, done)
		}
	}
}
