// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRateResource(t *testing.T) {
	hdr := func(res string) http.Header {
		h := http.Header{}
		if res != "" {
			h.Set("X-RateLimit-Resource", res)
		}
		return h
	}
	cases := []struct{ method, path, header, want string }{
		{"GET", "/repos/a/b/actions/jobs/1", "", "core"},
		{"GET", "/repos/a/b/actions/runners?per_page=100&name=r1", "", "core"},
		{"GET", "/orgs/a/actions/runners", "", "core"},
		{"GET", "/app/installations", "", "core"},
		{"POST", "/repos/a/b/actions/runners/generate-jitconfig", "", "unlabeled:generate_jitconfig"},
		{"DELETE", "/repos/a/b/actions/runners/7", "", "unlabeled:delete_runner"},
		{"GET", "/repos/a/b/actions/runs?status=queued", "", "core"},
		{"PUT", "/repos/a/b/x", "", "unlabeled:other"},
		{"POST", "/repos/a/b/actions/jobs/1/rerun", "", "unlabeled:rerun_job"},
		{"POST", "/api/v3/repos/a/b/actions/jobs/1/rerun", "", "unlabeled:rerun_job"},
		{"POST", "/api/v3/app/installations/9/access_tokens", "", "unlabeled:installation_token"},
		// The header wins.
		{"POST", "/repos/a/b/actions/runners/generate-jitconfig", "core", "core"},
		{"POST", "/orgs/a/actions/runners/generate-jitconfig", "actions_runner_registration", "actions_runner_registration"},
		{"GET", "/repos/a/b/actions/jobs/1", "graphql", "graphql"},
	}
	for _, c := range cases {
		if got := RateResource(c.method, c.path, hdr(c.header)); got != c.want {
			t.Errorf("%s %s header %q: %q, want %q", c.method, c.path, c.header, got, c.want)
		}
	}
	if got := RateResource("GET", "/repos/a/b/actions/jobs/1", nil); got != "core" {
		t.Errorf("nil header: %q", got)
	}
}

// twoBuckets is a fake GitHub with two rate-limit buckets, as on GCE: the
// JIT config and the runner deletes count in one, the reads in the other.
// jitRes is the X-RateLimit-Resource header of the JIT answers ("" for
// no header). The reads always have the header "core".
func twoBuckets(t *testing.T, core, jit *atomic.Int64, jitRes string, reset time.Time) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/generate-jitconfig") || r.Method == http.MethodDelete {
			w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(jit.Add(-1), 10))
			if jitRes != "" {
				w.Header().Set("X-RateLimit-Resource", jitRes)
			}
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"runner":{"id":1},"encoded_jit_config":"x"}`))
			return
		}
		w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(core.Add(-1), 10))
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Write([]byte(`{"status":"queued"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The budget guard (OptionalLow) and the reserve use the bucket of the
// core reads only. A falling JIT bucket does not stop the optional steps,
// also when its answers have no header or the header "core". A falling
// core bucket does.
func TestGuardIgnoresJITBucket(t *testing.T) {
	for _, jitRes := range []string{"", "core", "actions_runner_registration"} {
		t.Run("jit header "+jitRes, func(t *testing.T) {
			now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
			core, jit := &atomic.Int64{}, &atomic.Int64{}
			core.Store(4001)
			jit.Store(1001) // after the first call: 1000 left, the floor of 20 %
			srv := twoBuckets(t, core, jit, jitRes, now.Add(30*time.Minute))
			res := &Reserve{Percent: 10, OptionalPercent: 20, Now: func() time.Time { return now }}
			c := &Client{BaseURL: srv.URL, Tokens: StaticToken("t"), Reserve: res, Now: func() time.Time { return now }}
			tgt := Target{Owner: "acme", Repo: "web", InstallationID: 7}
			ctx := context.Background()

			if _, err := c.JobStatus(ctx, tgt, 1); err != nil { // core: 4000 left
				t.Fatal(err)
			}
			// The JIT bucket falls to 400 (8 % of 5000): below the guard
			// floor and below the reserve.
			for i := range 600 {
				if _, err := c.GenerateJITConfig(ctx, tgt, "r"+strconv.Itoa(i), []string{"jobvm"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.DeleteRunner(ctx, tgt, 1); err != nil {
				t.Fatal(err)
			}
			if jit.Load() != 400 {
				t.Fatalf("jit bucket %d, want 400", jit.Load())
			}
			if b, low := res.OptionalLow("acme"); low {
				t.Fatalf("the JIT bucket moved the guard: %+v", b)
			}
			if l, _ := res.low("acme"); l {
				t.Fatal("the JIT bucket moved the reserve")
			}
			// The core bucket falls below the floor (1000 of 5000).
			core.Store(1000)
			if _, err := c.JobStatus(ctx, tgt, 2); err != nil { // 999 left
				t.Fatal(err)
			}
			b, low := res.OptionalLow("acme")
			if !low || b.Remaining != 999 {
				t.Fatalf("core 999 left: low %v budget %+v; want low with 999", low, b)
			}
			// A later JIT answer with more calls left does not lift it.
			jit.Store(4000)
			if _, err := c.GenerateJITConfig(ctx, tgt, "late", []string{"jobvm"}); err != nil {
				t.Fatal(err)
			}
			if b, low := res.OptionalLow("acme"); !low || b.Remaining != 999 {
				t.Errorf("a JIT answer changed the guard: low %v budget %+v", low, b)
			}
		})
	}
}

// The pool keeps the core bucket of the reads for its rank. A JIT answer
// with the header "core" does not replace it; a JIT answer with no
// header gets its own bucket.
func TestPoolCoreBucketFromReads(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	p := NewPool(Credential{Name: "tok", Token: StaticToken("t")})
	p.Now = func() time.Time { return now }
	p.mu.Lock()
	cs := p.creds[0]
	p.mu.Unlock()
	h := func(rem int, res string) http.Header {
		x := http.Header{"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {strconv.Itoa(rem)},
			"X-Ratelimit-Reset": {strconv.FormatInt(now.Add(time.Hour).Unix(), 10)}}
		if res != "" {
			x.Set("X-RateLimit-Resource", res)
		}
		return x
	}
	p.record(cs, 0, "GET", "/repos/a/b/actions/jobs/1", 200, h(3000, ""), nil)
	p.record(cs, 0, "POST", "/repos/a/b/actions/runners/generate-jitconfig", 201, h(4900, "core"), nil)
	p.record(cs, 0, "POST", "/repos/a/b/actions/runners/generate-jitconfig", 201, h(4800, ""), nil)
	p.mu.Lock()
	defer p.mu.Unlock()
	st := cs.inst[0]
	if got := st.remaining(now); got != 3000 {
		t.Errorf("rank budget %d, want 3000 (the core reads)", got)
	}
	if b, ok := st.seqs["unlabeled:generate_jitconfig"].Write(); !ok || b.Remaining != 4800 {
		t.Errorf("JIT bucket with no header: %+v %v", b, ok)
	}
}
