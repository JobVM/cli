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

func TestSequencesAdd(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 40, 0, 0, time.UTC)
	rr := now.Add(40 * time.Minute) // the reset of the read sequence
	rw := now.Add(8 * time.Minute)  // the reset of the write sequence
	b := func(rem int64, reset time.Time, at time.Time) Bucket {
		return Bucket{Resource: "core", Limit: 5000, Remaining: rem, Reset: reset, Seen: at}
	}
	type step struct {
		method string
		b      Bucket
		want   string
	}
	check := func(t *testing.T, steps []step) *Sequences {
		t.Helper()
		s := &Sequences{}
		for i, st := range steps {
			if got := s.Add(st.method, st.b); got != st.want {
				t.Fatalf("step %d (%s %d): %s, want %s", i, st.method, st.b.Remaining, got, st.want)
			}
		}
		return s
	}

	t.Run("one bucket", func(t *testing.T) {
		r2 := rr.Add(time.Hour)
		s := check(t, []step{
			{"GET", b(3000, rr, now), SequenceRead},
			{"POST", b(2999, rr, now), SequenceWrite},
			{"GET", b(2998, rr, now), SequenceRead},
			// The window passes. A write comes first in the new window.
			{"POST", b(4999, r2, rr.Add(time.Second)), SequenceWrite},
			{"GET", b(4998, r2, rr.Add(2*time.Second)), SequenceRead},
			{"GET", b(4997, r2, rr.Add(3*time.Second)), SequenceRead},
		})
		if r, _ := s.Read(); r.Remaining != 4997 {
			t.Errorf("read %+v", r)
		}
	})

	t.Run("two buckets as on GCE", func(t *testing.T) {
		s := check(t, []step{
			{"GET", b(3832, rr, now), SequenceRead},
			{"POST", b(4981, rw, now), SequenceWrite},
			{"GET", b(3809, rr, now), SequenceRead},
			// A runner list that GitHub counts in the write sequence.
			{"GET", b(4922, rw, now), SequenceWrite},
			{"GET", b(3708, rr, now), SequenceRead},
			{"DELETE", b(4915, rw, now), SequenceWrite},
			// The write sequence resets; the read sequence does not.
			{"POST", b(4999, rw.Add(time.Hour), rw.Add(time.Second)), SequenceWrite},
			{"GET", b(4998, rw.Add(time.Hour), rw.Add(2*time.Second)), SequenceWrite},
			{"GET", b(2843, rr, rw.Add(3*time.Second)), SequenceRead},
		})
		if r, _ := s.Read(); r.Remaining != 2843 {
			t.Errorf("read %+v, want 2843", r)
		}
		if w, _ := s.Write(); w.Remaining != 4998 {
			t.Errorf("write %+v, want 4998", w)
		}
	})

	t.Run("a start in the write sequence corrects itself", func(t *testing.T) {
		s := check(t, []step{
			{"GET", b(4980, rw, now), SequenceRead}, // not known yet
			{"GET", b(3830, rr, now), SequenceWrite},
			{"POST", b(4979, rw, now), SequenceWrite}, // the places change
			{"GET", b(3829, rr, now), SequenceRead},
			{"GET", b(4978, rw, now), SequenceWrite},
		})
		if r, _ := s.Read(); r.Remaining != 3829 {
			t.Errorf("read %+v, want 3829", r)
		}
	})

	t.Run("write-sequence GET after POST corrects on next read GET", func(t *testing.T) {
		s := check(t, []step{
			{"POST", b(4980, rw, now), SequenceWrite},
			{"GET", b(4979, rw, now.Add(time.Second)), SequenceRead},  // not known yet
			{"GET", b(900, rr, now.Add(2*time.Second)), SequenceRead}, // promotes to read at once
			{"GET", b(899, rr, now.Add(3*time.Second)), SequenceRead},
			{"GET", b(4978, rw, now.Add(4*time.Second)), SequenceWrite},
		})
		if r, _ := s.Read(); r.Remaining != 899 {
			t.Errorf("read %+v, want 899", r)
		}
		if w, _ := s.Write(); w.Remaining != 4978 {
			t.Errorf("write %+v, want 4978", w)
		}
	})

	t.Run("read rollover with write-sequence GET first recovers without a write", func(t *testing.T) {
		rr1 := now.Add(5 * time.Minute)
		rw1 := now.Add(40 * time.Minute)
		rr2 := rr1.Add(time.Hour)
		after := rr1.Add(time.Second)
		s := check(t, []step{
			{"GET", b(100, rr1, now), SequenceRead},
			{"POST", b(4950, rw1, now), SequenceWrite},
			// Read window expires while write window is still live.
			// First GET is counted in the write sequence.
			{"GET", b(4949, rw1, after), SequenceRead},
			// Next GET is in the new read window: must promote immediately.
			{"GET", b(950, rr2, after.Add(time.Second)), SequenceRead},
			{"GET", b(949, rr2, after.Add(2*time.Second)), SequenceRead},
		})
		if r, _ := s.Read(); r.Remaining != 949 || !r.Reset.Equal(rr2) {
			t.Errorf("read %+v, want remaining 949 reset %v", r, rr2)
		}
		if w, _ := s.Write(); w.Remaining != 4949 {
			t.Errorf("write %+v, want 4949", w)
		}
	})

	t.Run("no reset header", func(t *testing.T) {
		check(t, []step{
			{"GET", b(3000, time.Time{}, now), SequenceRead},
			{"POST", b(4000, time.Time{}, now), SequenceWrite},
			{"GET", b(2999, time.Time{}, now), SequenceRead},
		})
	})
}

// gceGitHub is a fake GitHub with two rate-limit sequences for one token,
// as on GCE (docs/research/tm27-gce-cancel-2026-12-01.md, "Regression on
// dev181"): both have the header "core", each has its own reset time. The
// JIT config, the runner deletes and the runner lists with writeList set
// count in the write sequence; the other calls in the read sequence.
func gceGitHub(t *testing.T, read, write *atomic.Int64, writeList *atomic.Bool, rr, rw time.Time) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Resource", "core")
		isList := r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/actions/runners")
		if r.Method != http.MethodGet || isList && writeList.Load() {
			w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(write.Add(-1), 10))
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(rw.Unix(), 10))
		} else {
			w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(read.Add(-1), 10))
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(rr.Unix(), 10))
		}
		switch {
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"runner":{"id":1},"encoded_jit_config":"x"}`))
		case isList:
			w.Write([]byte(`{"total_count":0,"runners":[]}`))
		default:
			w.Write([]byte(`{"status":"queued"}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A GET that GitHub counts in the write sequence (same resource "core")
// neither hides a low read sequence from the guard nor makes the guard act
// on a low write sequence. Before, the guard took each GET in "core" as a
// read value (the dev181 limit).
func TestGuardWriteSequenceGETs(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 40, 0, 0, time.UTC)
	rr, rw := now.Add(40*time.Minute), now.Add(8*time.Minute)
	ctx := context.Background()
	tgt := Target{Owner: "acme", Repo: "web", InstallationID: 7}
	setup := func(t *testing.T, read, write int64) (*Client, *Reserve, *Pool, *atomic.Int64, *atomic.Int64, *atomic.Bool) {
		r, w, wl := &atomic.Int64{}, &atomic.Int64{}, &atomic.Bool{}
		r.Store(read)
		w.Store(write)
		srv := gceGitHub(t, r, w, wl, rr, rw)
		res := &Reserve{Percent: 10, OptionalPercent: 20, Now: func() time.Time { return now }}
		p := NewPool(Credential{Name: "token", Token: StaticToken("t")})
		p.Now = func() time.Time { return now }
		sw := &Swappable{}
		sw.Set(p)
		return &Client{BaseURL: srv.URL, Tokens: sw, Reserve: res, Now: func() time.Time { return now }}, res, p, r, w, wl
	}

	t.Run("no hide", func(t *testing.T) {
		c, res, p, _, _, wl := setup(t, 1000, 4900)
		if _, err := c.JobStatus(ctx, tgt, 1); err != nil { // read: 999, below the floor
			t.Fatal(err)
		}
		if _, err := c.GenerateJITConfig(ctx, tgt, "r1", []string{"jobvm"}); err != nil {
			t.Fatal(err)
		}
		if _, low := res.OptionalLow("acme"); !low {
			t.Fatal("read sequence 999: want low")
		}
		wl.Store(true)
		if _, err := c.ListRunners(ctx, tgt); err != nil { // write sequence: 4898
			t.Fatal(err)
		}
		if b, low := res.OptionalLow("acme"); !low || b.Remaining != 999 {
			t.Fatalf("a GET in the write sequence lifted the guard: low %v %+v", low, b)
		}
		p.mu.Lock()
		rank := p.creds[0].inst[0].remaining(now)
		p.mu.Unlock()
		if rank != 999 {
			t.Errorf("rank budget %d, want 999 (the read sequence)", rank)
		}
	})

	t.Run("no trigger", func(t *testing.T) {
		c, res, _, _, _, wl := setup(t, 4001, 401)
		if _, err := c.JobStatus(ctx, tgt, 1); err != nil { // read: 4000
			t.Fatal(err)
		}
		if _, err := c.GenerateJITConfig(ctx, tgt, "r1", []string{"jobvm"}); err != nil { // write: 400
			t.Fatal(err)
		}
		wl.Store(true)
		for range 3 {
			if _, err := c.ListRunners(ctx, tgt); err != nil { // write: 397
				t.Fatal(err)
			}
		}
		if b, low := res.OptionalLow("acme"); low {
			t.Fatalf("GETs in a low write sequence moved the guard: %+v", b)
		}
		if l, _ := res.low("acme"); l {
			t.Fatal("GETs in a low write sequence moved the reserve")
		}
		st := res.State()
		if len(st) != 1 || st[0].Remaining != 4000 {
			t.Errorf("reserve state %+v, want 4000", st)
		}
	})
}

// The reserve keys the buckets by the credential and the installation.
// Two static tokens of one owner both have the installation 0; before,
// the last answer of one token replaced the bucket of the other.
func TestReserveTwoTokensOneOwner(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	reset := now.Add(30 * time.Minute)
	left := map[string]*atomic.Int64{"Bearer a": {}, "Bearer b": {}}
	left["Bearer a"].Store(4001)
	left["Bearer b"].Store(101)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Resource", "core")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(left[r.Header.Get("Authorization")].Add(-1), 10))
		w.Write([]byte(`{"status":"queued"}`))
	}))
	t.Cleanup(srv.Close)
	res := &Reserve{Percent: 10, OptionalPercent: 20, Now: func() time.Time { return now }}
	p := NewPool(Credential{Name: "a", Token: StaticToken("a")}, Credential{Name: "b", Token: StaticToken("b")})
	p.Now = func() time.Time { return now }
	c := &Client{BaseURL: srv.URL, Tokens: p, Reserve: res, Now: func() time.Time { return now }}
	tgt := Target{Owner: "acme", Repo: "web"}
	ctx := context.Background()
	// The first call goes to a (a tie: the first credential): 4000 left.
	// The second goes to b (unknown counts as 5000): 100 left.
	for i := range 2 {
		if _, err := c.JobStatus(ctx, tgt, int64(i)); err != nil {
			t.Fatal(err)
		}
	}
	if left["Bearer a"].Load() != 4000 || left["Bearer b"].Load() != 100 {
		t.Fatalf("calls: a %d b %d", left["Bearer a"].Load(), left["Bearer b"].Load())
	}
	if b, low := res.OptionalLow("acme"); low {
		t.Fatalf("token b hid token a: low with %+v", b)
	}
	// Token a falls below the floor too: now all tokens are low.
	left["Bearer a"].Store(901)
	res.observe("a", "acme", 0, "GET", "/repos/acme/web/actions/jobs/9", http.Header{
		"X-Ratelimit-Limit": {"5000"}, "X-Ratelimit-Remaining": {"900"}, "X-Ratelimit-Resource": {"core"},
		"X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)}})
	if b, low := res.OptionalLow("acme"); !low || b.Remaining != 900 {
		t.Fatalf("both tokens low: low %v %+v", low, b)
	}
}

// Pool.Status reports Sequence ("read" or "write") on each stored bucket
// and sorts read before write, also after a start-in-write swap.
func TestPoolStatusBucketSequence(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 40, 0, 0, time.UTC)
	rr, rw := now.Add(40*time.Minute), now.Add(8*time.Minute)
	p := NewPool(Credential{Name: "token", Token: StaticToken("t")})
	p.Now = func() time.Time { return now }
	p.mu.Lock()
	cs := p.creds[0]
	p.mu.Unlock()
	hdr := func(rem int, reset time.Time) http.Header {
		return http.Header{
			"X-Ratelimit-Limit":     {"5000"},
			"X-Ratelimit-Remaining": {strconv.Itoa(rem)},
			"X-Ratelimit-Reset":     {strconv.FormatInt(reset.Unix(), 10)},
			"X-Ratelimit-Resource":  {"core"},
		}
	}
	// Start with a write-sequence GET, then a read-sequence GET, then a POST (triggers swap).
	p.record(cs, 0, "GET", "/orgs/acme/actions/runners", 200, hdr(4980, rw), nil)
	p.record(cs, 0, "GET", "/repos/acme/web/actions/jobs/1", 200, hdr(3830, rr), nil)
	p.record(cs, 0, "POST", "/repos/acme/web/actions/runners/generate-jitconfig", 201, hdr(4979, rw), nil)

	st := p.Status()
	bs := st.Credentials[0].Installations[0].Buckets
	if len(bs) != 2 {
		t.Fatalf("buckets %+v, want 2", bs)
	}
	if bs[0].Sequence != SequenceRead || bs[0].Remaining != 3830 {
		t.Errorf("bucket[0] = %+v, want read 3830", bs[0])
	}
	if bs[1].Sequence != SequenceWrite || bs[1].Remaining != 4979 {
		t.Errorf("bucket[1] = %+v, want write 4979", bs[1])
	}
}
