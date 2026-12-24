// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"context"
	"testing"
	"time"
)

// TestRefreshNextTry: when the controller asks the license server again.
// The Jitter of the test is the half of each range. A server that does not
// answer gets a try each 1 to 2 hours. A refusal gets one in the next day.
// Before that time, no request goes out.
func TestRefreshNextTry(t *testing.T) {
	soon := t0.Add(90 * time.Minute)
	nextDay := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name  string
		code  int
		body  string // "NEW": a new lease
		reqs  int    // a lost answer gets one retry at once
		error string
		next  time.Time
	}{
		{"a new lease", 200, "NEW", 1, "", nextDay},
		{"no server", 503, "oops", 2, "http_503", soon},
		{"refused", 403, `{"error":"ended"}`, 1, CodeEnded, nextDay},
		{"broken chain", 200, "CHAIN", 1, CodeChain, nextDay},
	} {
		t.Run(c.name, func(t *testing.T) {
			var e *testEnv
			e = newTestEnv(t, func(r Request) (int, string) {
				switch c.body {
				case "NEW":
					return 200, `{"lease":"` + sign(t, devKey(), lease(2, r.LeaseID, e.now, 30)) + `"}`
				case "CHAIN":
					return 200, `{"lease":"` + sign(t, devKey(), lease(2, id(8), e.now, 30)) + `"}`
				}
				return c.code, c.body
			})
			ctx := context.Background()
			e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0.Add(-72*time.Hour), 30))})
			e.m.Tick(ctx)
			st := e.stored(t)
			if len(e.srv.reqs) != c.reqs || st.LastError != c.error || !st.LastRefresh.Equal(t0) || !st.NextRefresh.Equal(c.next) {
				t.Fatalf("%d requests, last error %q at %v, next %v; want %d, %q, %v, %v",
					len(e.srv.reqs), st.LastError, st.LastRefresh, st.NextRefresh, c.reqs, c.error, t0, c.next)
			}
			e.now = c.next.Add(-time.Second)
			e.m.Tick(ctx)
			if len(e.srv.reqs) != c.reqs {
				t.Errorf("%d requests before the next try; want %d", len(e.srv.reqs), c.reqs)
			}
			e.now = c.next
			e.m.Tick(ctx)
			if len(e.srv.reqs) != 2*c.reqs {
				t.Errorf("%d requests at the next try; want %d", len(e.srv.reqs), 2*c.reqs)
			}
		})
	}
}

// TestFirstRefreshPlan: a new lease with no plan gets a refresh in the
// next day. A lease of one day or more gets it at once.
func TestFirstRefreshPlan(t *testing.T) {
	for _, c := range []struct {
		age  time.Duration
		reqs int
	}{{23 * time.Hour, 0}, {24 * time.Hour, 1}} {
		var e *testEnv
		e = newTestEnv(t, func(r Request) (int, string) {
			return 200, `{"lease":"` + sign(t, devKey(), lease(2, r.LeaseID, e.now, 30)) + `"}`
		})
		e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0.Add(-c.age), 30))})
		e.m.Tick(context.Background())
		st := e.stored(t)
		if len(e.srv.reqs) != c.reqs || !st.NextRefresh.Equal(time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)) {
			t.Errorf("a lease of %v: %d requests, next %v; want %d and the next day", c.age, len(e.srv.reqs), st.NextRefresh, c.reqs)
		}
		e.now = e.now.Add(time.Hour)
		e.m.Tick(context.Background())
		if again := e.stored(t); len(e.srv.reqs) != c.reqs || !again.NextRefresh.Equal(st.NextRefresh) {
			t.Errorf("a lease of %v, one hour later: %d requests, next %v; want no change", c.age, len(e.srv.reqs), again.NextRefresh)
		}
	}
}

// TestStoreDownKeepsValidLicense: the controller read a valid lease, and
// then the state store does not answer for hours. The install stays
// valid: a fault of the store must not limit the jobs of a customer.
func TestStoreDownKeepsValidLicense(t *testing.T) {
	e := newTestEnv(t, func(Request) (int, string) { return 500, "" })
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0, 30)), NextRefresh: t0.Add(24 * time.Hour)})
	ctx := context.Background()
	if _, err := e.m.Load(ctx); err != nil || e.m.Status().State != StateValid {
		t.Fatalf("load: %v, %+v", err, e.m.Status())
	}
	e.m.Store = &failStore{}
	for range 3 {
		e.now = e.now.Add(FailOpenFor)
		if _, err := e.m.Load(ctx); err == nil {
			t.Fatal("no error of the store")
		}
		if s := e.m.Status(); s.State != StateValid || s.Degraded {
			t.Fatalf("status %+v; want valid", s)
		}
	}
}
