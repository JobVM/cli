// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// reserveServer answers each call with the rate-limit headers of a 5000
// limit and the remaining value in *rem.
func reserveServer(t *testing.T, rem *atomic.Int64, reset time.Time) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	calls := &atomic.Int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(rem.Load(), 10))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Write([]byte(`{"status":"queued"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, calls
}

func TestReserveDefersLowPriorityCalls(t *testing.T) {
	now := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	rem := &atomic.Int64{}
	rem.Store(4000)
	srv, calls := reserveServer(t, rem, now.Add(30*time.Minute))
	var deferred []string
	res := &Reserve{Percent: 10, Now: func() time.Time { return now },
		OnDefer: func(method, path string) { deferred = append(deferred, method+" "+path) }}
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("t"), Reserve: res, Now: func() time.Time { return now }}
	tgt := Target{Owner: "acme", Repo: "web", InstallationID: 7}
	ctx := context.Background()
	low := WithLowPriority(ctx)

	// Above the reserve: a low-priority call goes out.
	if _, err := c.JobStatus(low, tgt, 1); err != nil {
		t.Fatal(err)
	}
	// The answer says 499 left: below the reserve of 500 (10% of 5000).
	rem.Store(499)
	if _, err := c.JobStatus(ctx, tgt, 2); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("calls %d, want 2", got)
	}
	// A low-priority call now waits: no HTTP call, a rate-limit error
	// with the reset time.
	_, err := c.JobStatus(low, tgt, 3)
	if !IsRateLimited(err) || !IsReserved(err) {
		t.Fatalf("want a reserve error, got %v", err)
	}
	if ae := err.(*APIError); !ae.RetryAt.Equal(now.Add(30 * time.Minute).Truncate(time.Second)) {
		t.Errorf("retry at %s", ae.RetryAt)
	}
	if calls.Load() != 2 || len(deferred) != 1 || deferred[0] != "GET /repos/acme/web/actions/jobs/3" {
		t.Errorf("calls %d deferred %v", calls.Load(), deferred)
	}
	// A critical call (no mark) still goes out.
	if _, err := c.JobStatus(ctx, tgt, 4); err != nil {
		t.Fatal(err)
	}
	// Another owner has no known bucket: its low call goes out.
	if _, err := c.JobStatus(low, Target{Owner: "other", Repo: "x", InstallationID: 8}, 5); err != nil {
		t.Fatal(err)
	}
	// After the reset time, the bucket counts as full again.
	now = now.Add(31 * time.Minute)
	if _, err := c.JobStatus(low, tgt, 6); err != nil {
		t.Fatalf("after the reset: %v", err)
	}
	if st := res.State(); len(st) != 2 {
		t.Errorf("state %+v", st)
	}
}

func TestReserveOff(t *testing.T) {
	now := time.Now()
	rem := &atomic.Int64{}
	rem.Store(1)
	srv, calls := reserveServer(t, rem, now.Add(time.Hour))
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("t"), Reserve: &Reserve{Percent: 0}}
	tgt := Target{Owner: "acme", Repo: "web"}
	low := WithLowPriority(context.Background())
	for i := 0; i < 2; i++ {
		if _, err := c.JobStatus(low, tgt, 1); err != nil {
			t.Fatal(err)
		}
	}
	// No Reserve at all.
	c.Reserve = nil
	if _, err := c.JobStatus(low, tgt, 1); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 {
		t.Errorf("calls %d", calls.Load())
	}
}

func TestReserveMultipleInstallations(t *testing.T) {
	// Two Apps on one owner: the owner is low only when all its
	// installations are below the reserve.
	now := time.Now()
	r := &Reserve{Percent: 10, Now: func() time.Time { return now }}
	h := func(rem int) http.Header {
		return http.Header{"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {strconv.Itoa(rem)},
			"X-Ratelimit-Reset": {strconv.FormatInt(now.Add(time.Hour).Unix(), 10)}}
	}
	r.observe("", "Acme", 11, "GET", "/repos/acme/web/actions/jobs/1", h(100))
	if low, _ := r.low("acme"); !low {
		t.Error("one installation below the reserve: want low")
	}
	r.observe("", "acme", 21, "GET", "/repos/acme/web/actions/jobs/1", h(3000))
	if low, _ := r.low("ACME"); low {
		t.Error("the second installation has budget: want not low")
	}
	// A non-core bucket does not count.
	g := h(1)
	g.Set("X-RateLimit-Resource", "graphql")
	r.observe("", "acme", 21, "GET", "/repos/acme/web/actions/jobs/1", g)
	if low, _ := r.low("acme"); low {
		t.Error("graphql bucket changed the core state")
	}
}

// The budget guard (OptionalLow): a higher floor than the reserve, the
// same rule for several installations and for the reset time.
func TestReserveOptionalLow(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	reset := now.Add(40 * time.Minute)
	h := func(rem int) http.Header {
		return http.Header{"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {strconv.Itoa(rem)},
			"X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)}, "X-Ratelimit-Resource": {"core"}}
	}
	r := &Reserve{Percent: 10, OptionalPercent: 20, Now: func() time.Time { return now }}
	if _, low := r.OptionalLow("acme"); low {
		t.Error("no known bucket: want not low")
	}
	r.observe("", "Acme", 7, "GET", "/repos/acme/web/actions/jobs/1", h(1000)) // the floor is 1000: not below it
	if _, low := r.OptionalLow("acme"); low {
		t.Error("1000 left of 5000: want not low")
	}
	r.observe("", "acme", 7, "GET", "/repos/acme/web/actions/jobs/1", h(999))
	b, low := r.OptionalLow("ACME")
	if !low || b.Owner != "acme" || b.Remaining != 999 || b.Limit != 5000 || b.Floor != 1000 || !b.Reset.Equal(reset) {
		t.Errorf("999 left: low %v budget %+v", low, b)
	}
	// The reserve of the low-priority calls (10 %) does not act yet.
	if l, _ := r.low("acme"); l {
		t.Error("999 left: the reserve acts; want only the guard")
	}
	// A second installation with budget: not low.
	r.observe("", "acme", 8, "GET", "/repos/acme/web/actions/jobs/1", h(4000))
	if _, low := r.OptionalLow("acme"); low {
		t.Error("a second installation with budget: want not low")
	}
	r.observe("", "acme", 8, "GET", "/repos/acme/web/actions/jobs/1", h(10))
	if b, low := r.OptionalLow("acme"); !low || b.Remaining != 999 {
		t.Errorf("both low: low %v budget %+v; want the highest remaining 999", low, b)
	}
	// After the reset time the bucket counts as full.
	now = reset.Add(time.Second)
	if _, low := r.OptionalLow("acme"); low {
		t.Error("after the reset: want not low")
	}
	// Off: OptionalPercent 0, also with the reserve on.
	off := &Reserve{Percent: 10, Now: func() time.Time { return now }}
	off.observe("", "acme", 7, "GET", "/repos/acme/web/actions/jobs/1", h(1))
	if _, low := off.OptionalLow("acme"); low {
		t.Error("guard off: want not low")
	}
	var none *Reserve
	if _, low := none.OptionalLow("acme"); low {
		t.Error("nil reserve: want not low")
	}
	// The guard alone (reserve off) still reads the headers.
	only := &Reserve{OptionalPercent: 20, Now: func() time.Time { return now }}
	reset = now.Add(time.Hour)
	only.observe("", "acme", 7, "GET", "/repos/acme/web/actions/jobs/1", h(5))
	if _, low := only.OptionalLow("acme"); !low {
		t.Error("guard on, reserve off: want low")
	}
	if l, _ := only.low("acme"); l {
		t.Error("reserve off: low() must stay false")
	}
}

// OptionalLow and observe run in many tasks at the same time (go test
// -race finds a data race).
func TestReserveOptionalLowConcurrent(t *testing.T) {
	reset := time.Now().Add(time.Hour)
	r := &Reserve{Percent: 10, OptionalPercent: 20}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for n := range 200 {
				h := http.Header{"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {strconv.Itoa(n * 10)},
					"X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)}, "X-Ratelimit-Resource": {"core"}}
				r.observe("", "acme", int64(i%3), "GET", "/repos/acme/web/actions/jobs/1", h)
			}
		}()
		go func() {
			defer wg.Done()
			for range 200 {
				if b, low := r.OptionalLow("acme"); low && b.Remaining >= b.Floor && b.Floor > 0 {
					t.Errorf("low with %d left (floor %d)", b.Remaining, b.Floor)
				}
				for _, st := range r.State() {
					if st.Remaining < 0 {
						t.Errorf("negative remaining in state: %+v", st)
					}
					if st.Low && st.Remaining >= st.Reserve && st.Reserve > 0 {
						t.Errorf("inconsistent state: low with %d >= %d", st.Remaining, st.Reserve)
					}
				}
			}
		}()
	}
	wg.Wait()
}

// A removed, uninstalled, or broken credential must not keep OptionalLow
// or the reserve from acting (even after its old reset time passes).
func TestReserveIgnoresRemovedOrBrokenToken(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	p := NewPool(
		Credential{Name: "a", Token: StaticToken("ta")},
		Credential{Name: "b", Token: StaticToken("tb")},
	)
	p.Now = clock
	r := &Reserve{Percent: 10, OptionalPercent: 20, Now: clock, Usable: p.TokenUsable}
	hdr := func(rem int, reset time.Time) http.Header {
		return http.Header{
			"X-Ratelimit-Limit":     {"5000"},
			"X-Ratelimit-Remaining": {strconv.Itoa(rem)},
			"X-Ratelimit-Reset":     {strconv.FormatInt(reset.Unix(), 10)},
			"X-Ratelimit-Resource":  {"core"},
		}
	}
	r.observe("a", "acme", 0, "GET", "/repos/acme/web/actions/jobs/1", hdr(300, now.Add(50*time.Minute)))
	r.observe("b", "acme", 0, "GET", "/repos/acme/web/actions/jobs/2", hdr(4500, now.Add(10*time.Minute)))
	if _, low := r.OptionalLow("acme"); low {
		t.Fatal("token b is usable with 4500 left: want not low")
	}

	// Token b becomes broken (HTTP 401): guard and reserve must act now.
	p.mu.Lock()
	csB := p.creds[1]
	p.mu.Unlock()
	p.record(csB, 0, "GET", "/repos/acme/web/actions/jobs/3", http.StatusUnauthorized, nil, &APIError{Status: http.StatusUnauthorized})
	if b, low := r.OptionalLow("acme"); !low || b.Remaining != 300 {
		t.Fatalf("token b broken: low=%v budget=%+v, want low 300", low, b)
	}
	if low, _ := r.low("acme"); !low {
		t.Fatal("token b broken: want reserve low")
	}

	// Token b is removed from the pool and its old reset passes: still low.
	p.Load([]Credential{{Name: "a", Token: StaticToken("ta")}})
	now = now.Add(20 * time.Minute) // past b's 10m reset, before a's 50m reset
	if b, low := r.OptionalLow("acme"); !low || b.Remaining != 300 {
		t.Fatalf("token b removed after reset: low=%v budget=%+v, want low 300", low, b)
	}
	if low, _ := r.low("acme"); !low {
		t.Fatal("token b removed after reset: want reserve low")
	}
}

// An owner that has only write-sequence answers must not appear in
// State with Remaining: -1.
func TestReserveStateSkipsWriteOnlyOwner(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	r := &Reserve{Percent: 10, OptionalPercent: 20, Now: func() time.Time { return now }}
	h := http.Header{
		"X-Ratelimit-Limit":     {"5000"},
		"X-Ratelimit-Remaining": {"4900"},
		"X-Ratelimit-Reset":     {strconv.FormatInt(now.Add(time.Hour).Unix(), 10)},
		"X-Ratelimit-Resource":  {"core"},
	}
	r.observe("a", "writeonly", 1, "POST", "/repos/writeonly/web/actions/runners/generate-jitconfig", h)
	if st := r.State(); len(st) != 0 {
		t.Fatalf("write-only owner appeared in State: %+v", st)
	}
	r.observe("a", "acme", 1, "GET", "/repos/acme/web/actions/jobs/1", h)
	st := r.State()
	if len(st) != 1 || st[0].Owner != "acme" || st[0].Remaining != 4900 || st[0].Low {
		t.Fatalf("state = %+v, want single acme entry with 4900", st)
	}
}
