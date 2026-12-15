// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// newKey is a second test key ("dev-1"): the key of the server after a
// key rotation.
func newKey() ed25519.PrivateKey {
	s := sha256.Sum256([]byte("jobvm license dev-1: a second test key"))
	return ed25519.NewKeyFromSeed(s[:])
}

func signNew(t *testing.T, l Lease) string {
	l.Kid = "dev-1"
	return sign(t, newKey(), l)
}

// newOnlyVerifier knows only dev-1: a release that removed dev-0.
func newOnlyVerifier() *Verifier {
	return &Verifier{Keys: map[string]ed25519.PublicKey{"dev-1": newKey().Public().(ed25519.PublicKey)}, AllowDevKeys: true}
}

// Review 2026-12-14, F-01: a release removed the key of the stored lease.
// The controller sends the lease ID and the license ID of that lease at
// once, not "" after NextRefresh, so the server continues the chain.
func TestUnknownKeyRefreshesAtOnce(t *testing.T) {
	var e *testEnv
	e = newTestEnv(t, func(r Request) (int, string) {
		return 200, `{"lease":"` + signNew(t, lease(2, r.LeaseID, e.now, 30)) + `"}`
	})
	e.m.Verifier = newOnlyVerifier()
	e.m.LicenseID = "" // the license ID comes from the stored lease
	old := sign(t, devKey(), lease(1, "", t0.Add(-2*time.Hour), 30))
	e.put(t, Stored{InstallID: install, Token: old, NextRefresh: t0.Add(30 * time.Hour), LastRefresh: t0.Add(-2 * time.Hour)})
	ctx := context.Background()

	e.m.Tick(ctx)
	if len(e.srv.reqs) != 1 {
		t.Fatalf("requests %d; want 1 at once", len(e.srv.reqs))
	}
	if r := e.srv.reqs[0]; r.LeaseID != id(1) || r.LicenseID != "lic-1" || r.ProjectHash != Hash("lic-1", "my-project") {
		t.Fatalf("request %+v", r)
	}
	if s := e.m.Status(); s.State != StateValid || s.Lease.LeaseID != id(2) || s.Lease.Kid != "dev-1" {
		t.Fatalf("status %+v", s)
	}
	// The new lease verifies: the normal plan applies again.
	e.now = e.now.Add(2 * time.Hour)
	e.m.Tick(ctx)
	if len(e.srv.reqs) != 1 {
		t.Fatalf("requests %d after the new lease", len(e.srv.reqs))
	}
}

// The retries of a stored lease with an unknown key: at most one try in
// each unknownKeyRetry.
func TestUnknownKeyRetryPace(t *testing.T) {
	e := newTestEnv(t, func(Request) (int, string) { return 500, "" })
	e.m.Verifier = newOnlyVerifier()
	old := sign(t, devKey(), lease(1, "", t0.Add(-2*time.Hour), 30))
	e.put(t, Stored{InstallID: install, Token: old, NextRefresh: t0.Add(40 * time.Hour)})
	ctx := context.Background()
	e.m.Tick(ctx)
	first := len(e.srv.reqs) // one try and one lost-answer retry
	if first == 0 || e.srv.reqs[0].LeaseID != id(1) {
		t.Fatalf("requests %+v", e.srv.reqs)
	}
	e.now = e.now.Add(30 * time.Minute)
	e.m.Tick(ctx)
	if len(e.srv.reqs) != first {
		t.Fatalf("a try after 30 minutes")
	}
	e.now = e.now.Add(31 * time.Minute)
	e.m.Tick(ctx)
	if len(e.srv.reqs) <= first {
		t.Fatalf("no try after 61 minutes")
	}
}

// Only an unknown key ID gives the unverified IDs. A lease with a known key
// and a bad signature gives nothing.
func TestUnknownKeyIDsOnlyForUnknownKey(t *testing.T) {
	m := &Manager{Verifier: newOnlyVerifier()}
	l := lease(1, "", t0, 30)
	l.Kid = "dev-1"
	forged := sign(t, devKey(), l) // kid dev-1, signed with another key
	if _, err := m.verifier().Verify(forged); !errors.Is(err, ErrSignature) {
		t.Fatalf("verify: %v", err)
	}
	if _, _, ok := m.unknownKeyIDs(Stored{Token: forged}); ok {
		t.Fatal("IDs of a lease with a bad signature")
	}
	if m.storedLeaseID(Stored{Token: forged}) != "" || m.licenseID(Stored{Token: forged}) != "" {
		t.Fatal("IDs of a lease with a bad signature")
	}
	old := sign(t, devKey(), lease(1, "", t0, 30))
	if lid, lic, ok := m.unknownKeyIDs(Stored{Token: old}); !ok || lid != id(1) || lic != "lic-1" {
		t.Fatalf("unknown key: %q %q %v", lid, lic, ok)
	}
	for _, bad := range []string{"", "jvl1.", "jvl1.e30.x", "jvl1.!!!.x", "abc"} {
		if _, _, ok := peekIDs(bad); ok {
			t.Fatalf("peekIDs(%q) ok", bad)
		}
	}
}

// Review 2026-12-14, F-12: the refresh does not follow a redirect, so the
// license ID never goes to another URL.
func TestRefreshRefusesRedirect(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer other.Close()
	for _, code := range []int{301, 302, 307, 308} {
		redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/v1/lease", code)
		}))
		for _, hc := range []*http.Client{nil, {Timeout: time.Second}} {
			c := Client{URL: redir.URL + "/v1/lease", HTTP: hc}
			_, got, err := c.Refresh(context.Background(), Request{InstallID: install, LicenseID: "lic-secret"})
			if err == nil || got != CodeBadReply {
				t.Fatalf("HTTP %d: code %q err %v", code, got, err)
			}
		}
		redir.Close()
	}
	if hits.Load() != 0 {
		t.Fatalf("the redirect target got %d requests", hits.Load())
	}
}

func waitTick(t *testing.T, m *Manager) {
	t.Helper()
	for range 200 {
		m.mu.Lock()
		busy := m.ticking
		m.mu.Unlock()
		if !busy {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the background tick did not end")
}

// Review 2026-12-14, F-13: with TickOnUse, an instance that the janitor
// does not reach reads the state store at most once per TickEvery.
func TestTickOnUse(t *testing.T) {
	e := newTestEnv(t, func(Request) (int, string) { return 500, "" })
	e.m.Client = nil // no refresh in this test
	ctx := context.Background()
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0.Add(-time.Hour), 30))})

	// Without TickOnUse, ForJob reads memory only.
	e.m.ForJob(ctx, 7)
	waitTick(t, e.m)
	if e.m.Status().State != "" {
		t.Fatalf("a tick without TickOnUse: %+v", e.m.Status())
	}

	e.m.TickOnUse = true
	e.m.ForJob(ctx, 7)
	waitTick(t, e.m)
	if s := e.m.Status(); s.State != StateValid || s.Lease.LeaseID != id(1) {
		t.Fatalf("status %+v", s)
	}
	// Another lease in the store (for example "jobvm license install").
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(2, id(1), t0, 30))})
	e.now = e.now.Add(TickEvery - time.Second)
	e.m.ForJob(ctx, 7)
	waitTick(t, e.m)
	if e.m.Status().Lease.LeaseID != id(1) {
		t.Fatal("a second tick before TickEvery")
	}
	e.now = e.now.Add(time.Second)
	e.m.TickIfDue(ctx)
	waitTick(t, e.m)
	if e.m.Status().Lease.LeaseID != id(2) {
		t.Fatalf("no tick after TickEvery: %+v", e.m.Status())
	}
}
