// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

// devKey is the private key of the test key ID "dev-0" (keys.go).
func devKey() ed25519.PrivateKey {
	s := sha256.Sum256([]byte("jobvm license dev-0: a test key; never a production key"))
	return ed25519.NewKeyFromSeed(s[:])
}

var t0 = time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

const install = "11111111-2222-4333-8444-555555555555"

func id(n int) string { return strings.Repeat("0", 31) + strconv.Itoa(n%10) }

func lease(n int, prev string, issued time.Time, days int) Lease {
	return Lease{V: 1, LeaseID: id(n), Prev: prev, InstallID: install, LicenseID: "lic-1", Tier: "growth",
		Orgs: []int64{}, IssuedAt: issued, ExpiresAt: issued.Add(time.Duration(days) * 24 * time.Hour), Kid: "dev-0"}
}

func sign(t *testing.T, key ed25519.PrivateKey, l Lease) string {
	t.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	return Prefix + base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, b))
}

// testVerifier accepts the test key dev-0. The tests give it to the
// code; a normal build has no dev key (keys.go).
func testVerifier() Verifier {
	return Verifier{Keys: map[string]ed25519.PublicKey{"dev-0": devKey().Public().(ed25519.PublicKey)}, AllowDevKeys: true}
}

func TestEmbeddedKeys(t *testing.T) {
	keys, err := ParseKeys(productionKeys)
	if err != nil {
		t.Fatal(err)
	}
	for kid := range keys {
		if strings.HasPrefix(kid, "dev-") {
			t.Errorf("productionKeys has the test key %q; put test keys in keys_devkeys.go", kid)
		}
	}
	if len(devKeys) > 0 {
		dk, err := ParseKeys(devKeys)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(dk["dev-0"], devKey().Public().(ed25519.PublicKey)) {
			t.Fatal("dev-0 does not match the test seed")
		}
	}
}

// TestDefaultVerifierRefusesDevKey (security review H1): a build without
// the tag jobvm_devkeys refuses a lease that dev-0 signed, whatever the
// version string. A build with the tag accepts it.
func TestDefaultVerifierRefusesDevKey(t *testing.T) {
	tok := sign(t, devKey(), lease(1, "", t0, 30))
	v := DefaultVerifier()
	_, err := v.Verify(tok)
	if devKeys == nil {
		if !errors.Is(err, ErrUnknownKey) || v.AllowDevKeys {
			t.Fatalf("a normal build: dev-0 lease gives %v (AllowDevKeys %v), want ErrUnknownKey", err, v.AllowDevKeys)
		}
		if s := Evaluate(Stored{InstallID: install, Token: tok}, v, t0, ""); s.State != StateExpired || !s.Degraded {
			t.Fatalf("a normal build: dev-0 lease state %+v", s)
		}
		return
	}
	if err != nil {
		t.Fatalf("a jobvm_devkeys build refuses dev-0: %v", err)
	}
}

func TestVerify(t *testing.T) {
	v := testVerifier()
	good := sign(t, devKey(), lease(1, "", t0, 30))
	if l, err := v.Verify(good); err != nil || l.LeaseID != id(1) || l.Tier != "growth" {
		t.Fatalf("good: %+v %v", l, err)
	}

	_, other, _ := ed25519.GenerateKey(nil)
	if _, err := v.Verify(sign(t, other, lease(1, "", t0, 30))); !errors.Is(err, ErrSignature) {
		t.Errorf("bad signature: %v", err)
	}
	// A changed payload with the old signature.
	l2 := lease(1, "", t0, 300)
	b, _ := json.Marshal(l2)
	_, sig, _ := strings.Cut(strings.TrimPrefix(good, Prefix), ".")
	if _, err := v.Verify(Prefix + base64.RawURLEncoding.EncodeToString(b) + "." + sig); !errors.Is(err, ErrSignature) {
		t.Errorf("changed payload: %v", err)
	}
	unk := lease(1, "", t0, 30)
	unk.Kid = "prod-9"
	if _, err := v.Verify(sign(t, devKey(), unk)); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("unknown kid: %v", err)
	}
	// A release build refuses the dev keys.
	rel := v
	rel.AllowDevKeys = false
	if _, err := rel.Verify(good); !errors.Is(err, ErrUnknownKey) {
		t.Errorf("dev key in a release build: %v", err)
	}
	for name, tok := range map[string]string{"no prefix": strings.TrimPrefix(good, Prefix), "empty": "", "one part": Prefix + "abc", "three dots": good + ".x"} {
		if _, err := v.Verify(tok); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
	bad := lease(1, "", t0, 30)
	bad.Tier = "gold"
	if _, err := v.Verify(sign(t, devKey(), bad)); !errors.Is(err, ErrPayload) {
		t.Errorf("bad tier: %v", err)
	}
	bad = lease(1, "", t0, 30)
	bad.LeaseID = "xyz"
	if _, err := v.Verify(sign(t, devKey(), bad)); !errors.Is(err, ErrPayload) {
		t.Errorf("bad lease_id: %v", err)
	}
}

func TestEvaluateStates(t *testing.T) {
	v := testVerifier()
	if s := Evaluate(Stored{InstallID: install}, v, t0, ""); s.State != StateNone || !s.Degraded {
		t.Fatalf("none: %+v", s)
	}
	st := Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0, 30))}
	s := Evaluate(st, v, t0.Add(time.Hour), "")
	if s.State != StateValid || s.Degraded || s.Stale {
		t.Fatalf("valid: %+v", s)
	}
	if s := Evaluate(st, v, t0.Add(8*24*time.Hour), ""); s.State != StateValid || !s.Stale {
		t.Fatalf("stale after 7 days: %+v", s)
	}
	if s := Evaluate(st, v, t0.Add(30*24*time.Hour), ""); s.State != StateExpired || !s.Degraded {
		t.Fatalf("expired: %+v", s)
	}
	other := st
	other.InstallID = "another"
	if s := Evaluate(other, v, t0, ""); s.State != StateExpired {
		t.Fatalf("another install: %+v", s)
	}
	// The organizations in a lease never change the state (v1: a license
	// covers all organizations of the legal entity).
	l := lease(2, "", t0, 30)
	l.Orgs = []int64{42}
	if s := Evaluate(Stored{InstallID: install, Token: sign(t, devKey(), l)}, v, t0, ""); s.State != StateValid {
		t.Fatalf("orgs: %+v", s)
	}
	// The summary has the lease_id, never the token.
	if sum := Evaluate(st, v, t0, "").Summary(); !strings.Contains(sum, id(1)) || strings.Contains(sum, Prefix) {
		t.Fatalf("summary %q", sum)
	}
}

func TestClockRollback(t *testing.T) {
	v := testVerifier()
	// The controller saw day 40; the clock now says day 10.
	st := Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0, 30)), NewestSeen: t0.Add(40 * 24 * time.Hour)}
	s := Evaluate(st, v, t0.Add(10*24*time.Hour), "")
	if s.State != StateExpired || !s.ClockBehind {
		t.Fatalf("an old lease must stay expired: %+v", s)
	}
	// Accept also uses the newest time.
	if _, _, err := Accept(st, v, sign(t, devKey(), lease(2, id(1), t0, 30)), t0.Add(10*24*time.Hour), Chain, ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("accept: %v", err)
	}
}

func TestAcceptChain(t *testing.T) {
	v := testVerifier()
	st := Stored{InstallID: install}
	// No current lease: any prev.
	st, _, err := Accept(st, v, sign(t, devKey(), lease(1, id(7), t0, 30)), t0, Chain, "")
	if err != nil {
		t.Fatal(err)
	}
	// prev = current: accepted.
	st, l, err := Accept(st, v, sign(t, devKey(), lease(2, id(1), t0.Add(time.Hour), 30)), t0.Add(time.Hour), Chain, "")
	if err != nil || l.LeaseID != id(2) || !st.NewestSeen.Equal(t0.Add(time.Hour)) {
		t.Fatalf("chain: %v %+v", err, st)
	}
	// prev is an older lease (a copy of the state): refused, state unchanged.
	before := st
	if got, _, err := Accept(st, v, sign(t, devKey(), lease(3, id(1), t0, 30)), t0.Add(time.Hour), Chain, ""); !errors.Is(err, ErrChain) || got.Token != before.Token {
		t.Fatalf("old prev: %v", err)
	}
	// prev empty: only a new chain with ChainOrNew (jobvm license install).
	if _, _, err := Accept(st, v, sign(t, devKey(), lease(4, "", t0, 365)), t0.Add(time.Hour), Chain, ""); !errors.Is(err, ErrChain) {
		t.Fatalf("empty prev with Chain: %v", err)
	}
	if _, _, err := Accept(st, v, sign(t, devKey(), lease(4, "", t0, 365)), t0.Add(time.Hour), ChainOrNew, ""); err != nil {
		t.Fatalf("air-gapped: %v", err)
	}
	// Another install.
	l5 := lease(5, id(2), t0, 30)
	l5.InstallID = "other"
	if _, _, err := Accept(st, v, sign(t, devKey(), l5), t0, Chain, ""); !errors.Is(err, ErrInstall) {
		t.Fatalf("install: %v", err)
	}
	// Expired at arrival.
	if _, _, err := Accept(st, v, sign(t, devKey(), lease(6, id(2), t0, 1)), t0.Add(48*time.Hour), Chain, ""); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}
}

func TestEmergencyCodeAndInstall(t *testing.T) {
	ctx := context.Background()
	v := testVerifier()
	store := &provider.MemState{}
	key := StateKey("production")
	// The lease ran out (day 31); the server is down.
	st := Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0, 30))}
	if err := store.Put(ctx, key, st.Encode(), ""); err != nil {
		t.Fatal(err)
	}
	now := t0.Add(31 * 24 * time.Hour)
	if s, _ := Read(ctx, store, "", v, now, ""); s.State != StateExpired {
		t.Fatalf("before: %+v", s)
	}
	// An emergency code: a short lease with prev = the current lease_id.
	code := sign(t, devKey(), lease(2, id(1), now, 14))
	if _, err := Install(ctx, store, "", v, sign(t, devKey(), lease(3, id(9), now, 14)), now, Chain, ""); !errors.Is(err, ErrChain) {
		t.Fatalf("a code for another lease: %v", err)
	}
	l, err := Install(ctx, store, "production", v, code, now, Chain, "")
	if err != nil || l.LeaseID != id(2) {
		t.Fatalf("extend: %v", err)
	}
	if s, _ := Read(ctx, store, "", v, now, ""); s.State != StateValid || s.Lease.LeaseID != id(2) {
		t.Fatalf("after: %+v", s)
	}
	// An air-gapped install with no state: the lease gives the install ID.
	store2 := &provider.MemState{}
	if _, err := Install(ctx, store2, "", v, sign(t, devKey(), lease(4, "", t0, 365)), t0, ChainOrNew, ""); err != nil {
		t.Fatal(err)
	}
	if s, _ := Read(ctx, store2, "", v, t0.Add(200*24*time.Hour), ""); s.State != StateValid || s.InstallID != install {
		t.Fatalf("air-gapped: %+v", s)
	}
}

func TestMergeOrgs(t *testing.T) {
	now := t0
	old := map[int64]time.Time{1: now.Add(-40 * 24 * time.Hour), 2: now.Add(-24 * time.Hour)}
	got := MergeOrgs(old, map[int64]time.Time{3: now, 2: now}, now)
	if len(got) != 2 || !got[1].IsZero() || !got[2].Equal(now.Truncate(24*time.Hour)) {
		t.Fatalf("merge %v", got)
	}
	big := map[int64]time.Time{}
	for i := range 250 {
		big[int64(i+1)] = now.Add(-time.Duration(i) * time.Hour)
	}
	if got := MergeOrgs(nil, big, now); len(got) != MaxOrgs {
		t.Fatalf("max: %d", len(got))
	}
	h := OrgHashes("lic-1", map[int64]time.Time{42: now}, now)
	want := sha256.Sum256([]byte("lic-1:42"))
	if len(h) != 1 || h[0] != hex.EncodeToString(want[:]) {
		t.Fatalf("hashes %v", h)
	}
}

// fakeServer is a license server for the refresh tests.
type fakeServer struct {
	mu     sync.Mutex
	t      *testing.T
	reqs   []Request
	answer func(r Request) (int, string)
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	var req Request
	if err := json.Unmarshal(b, &req); err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/lease" {
		f.t.Errorf("bad request %s %s %s", r.Method, r.URL.Path, b)
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	code, body := f.answer(req)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	io.WriteString(w, body)
}

type testEnv struct {
	m     *Manager
	store *provider.MemState
	srv   *fakeServer
	now   time.Time
	logs  *bytes.Buffer
	evs   *events.Memory
}

func newTestEnv(t *testing.T, answer func(r Request) (int, string)) *testEnv {
	e := &testEnv{store: &provider.MemState{}, now: t0, logs: &bytes.Buffer{}}
	e.srv = &fakeServer{t: t, answer: answer}
	hs := httptest.NewServer(e.srv)
	t.Cleanup(hs.Close)
	v := testVerifier()
	em, mem := events.NewMemory()
	e.evs = mem
	e.m = &Manager{Store: e.store, Verifier: &v, Client: &Client{URL: hs.URL + "/v1/lease"}, LicenseID: "lic-1",
		Version: "1.2.3", Project: "my-project", Events: em,
		JobsMonth: func(context.Context) (int64, error) { return 321, nil },
		Log:       slog.New(slog.NewJSONHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Now:       func() time.Time { return e.now }, Jitter: func(d time.Duration) time.Duration { return d / 2 }}
	return e
}

func (e *testEnv) put(t *testing.T, st Stored) {
	t.Helper()
	b, ver, _ := e.store.Get(context.Background(), StateKey(""))
	_ = b
	if err := e.store.Put(context.Background(), StateKey(""), st.Encode(), ver); err != nil {
		t.Fatal(err)
	}
}

func (e *testEnv) stored(t *testing.T) Stored {
	t.Helper()
	b, _, err := e.store.Get(context.Background(), StateKey(""))
	if err != nil {
		t.Fatal(err)
	}
	st, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (e *testEnv) reasons() []events.Reason {
	var out []events.Reason
	for _, ev := range e.evs.Events() {
		if ev.Name == events.LicenseState {
			out = append(out, ev.Reason)
		}
	}
	return out
}

func TestRefreshNewLeaseAndChain(t *testing.T) {
	var e *testEnv
	n := 1
	e = newTestEnv(t, func(r Request) (int, string) {
		n++
		tok := sign(t, devKey(), lease(n, r.LeaseID, e.now, 30))
		return 200, `{"lease":"` + tok + `"}`
	})
	ctx := context.Background()
	old := sign(t, devKey(), lease(1, "", t0.Add(-2*24*time.Hour), 30))
	e.put(t, Stored{InstallID: install, Token: old})
	e.m.Note(42)
	e.m.Tick(ctx) // the lease is 2 days old: a refresh at once
	if len(e.srv.reqs) != 1 {
		t.Fatalf("requests %d", len(e.srv.reqs))
	}
	r := e.srv.reqs[0]
	if r.InstallID != install || r.LicenseID != "lic-1" || r.LeaseID != id(1) || r.Version != "1.2.3" || r.JobsMonth != 321 ||
		r.ProjectHash != Hash("lic-1", "my-project") || len(r.OrgHashes) != 1 || r.OrgHashes[0] != Hash("lic-1", "42") {
		t.Fatalf("request %+v", r)
	}
	s := e.m.Status()
	if s.State != StateValid || s.Lease.LeaseID != id(2) || s.Lease.Prev != id(1) {
		t.Fatalf("status %+v", s)
	}
	st := e.stored(t)
	if st.NextRefresh.Before(e.now.Add(time.Hour)) || st.LastError != "" {
		t.Fatalf("stored %+v", st)
	}
	// The next tick on the same day sends nothing.
	e.m.Tick(ctx)
	if len(e.srv.reqs) != 1 {
		t.Fatalf("a second refresh on the same day")
	}
	// The next day: one refresh, which chains on lease 2.
	e.now = st.NextRefresh
	e.m.Tick(ctx)
	if len(e.srv.reqs) != 2 || e.srv.reqs[1].LeaseID != id(2) || e.m.Status().Lease.LeaseID != id(3) {
		t.Fatalf("day 2: %+v %+v", e.srv.reqs, e.m.Status())
	}
	got := e.reasons()
	if len(got) < 3 || got[0] != ReasonValid || got[1] != ReasonRefreshed {
		t.Fatalf("events %v", got)
	}
	// No token in the logs: only lease IDs.
	if strings.Contains(e.logs.String(), Prefix) || strings.Contains(e.logs.String(), strings.Split(old, ".")[2]) {
		t.Fatalf("a token in the logs:\n%s", e.logs)
	}
	for _, ev := range e.evs.Events() {
		b, _ := json.Marshal(ev)
		if strings.Contains(string(b), Prefix) {
			t.Fatalf("a token in an event: %s", b)
		}
	}
}

func TestRefreshErrorsNeverChangeState(t *testing.T) {
	for _, c := range []struct {
		name   string
		code   int
		body   string
		want   string
		reason events.Reason
	}{
		{"ended", 403, `{"error":"ended"}`, CodeEnded, ReasonRefreshError},
		{"unknown", 404, `{"error":"unknown"}`, CodeUnknown, ReasonRefreshError},
		{"clone", 409, `{"error":"clone_suspected"}`, CodeCloneSuspected, ReasonCloneSuspected},
		{"rate", 429, `{"error":"rate_limited"}`, CodeRateLimited, ReasonRefreshError},
		{"bad request", 400, `{"error":"bad_request"}`, CodeBadRequest, ReasonRefreshError},
		{"install limit", 403, `{"error":"install_limit"}`, CodeInstallLimit, ReasonRefreshError},
		{"5xx", 503, `oops`, "http_503", ReasonRefreshError},
		{"empty 200", 200, `{}`, CodeBadReply, ReasonRefreshError},
		{"bad signature", 200, "BADSIG", CodeBadLease, ReasonRefreshError},
		{"broken chain", 200, "CHAIN", CodeChain, ReasonRefreshError},
	} {
		t.Run(c.name, func(t *testing.T) {
			var e *testEnv
			e = newTestEnv(t, func(r Request) (int, string) {
				switch c.body {
				case "BADSIG":
					_, other, _ := ed25519.GenerateKey(nil)
					return 200, `{"lease":"` + sign(t, other, lease(2, r.LeaseID, e.now, 30)) + `"}`
				case "CHAIN":
					return 200, `{"lease":"` + sign(t, devKey(), lease(2, id(8), e.now, 30)) + `"}`
				}
				return c.code, c.body
			})
			ctx := context.Background()
			e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0.Add(-3*24*time.Hour), 30))})
			e.m.Tick(ctx)
			st := e.stored(t)
			if st.LastError != c.want {
				t.Fatalf("last error %q, want %q", st.LastError, c.want)
			}
			s := e.m.Status()
			if s.State != StateValid || s.Lease.LeaseID != id(1) {
				t.Fatalf("the state changed: %+v", s)
			}
			got := e.reasons()
			if got[len(got)-1] != c.reason {
				t.Fatalf("events %v", got)
			}
			if !st.NextRefresh.After(e.now) {
				t.Fatalf("no next try: %+v", st)
			}
		})
	}
}

// putFailStore is a MemState whose writes fail when fail is set.
type putFailStore struct {
	*provider.MemState
	fail bool
}

func (f *putFailStore) Put(ctx context.Context, key string, value []byte, version string) error {
	if f.fail {
		return errors.New("store down")
	}
	return f.MemState.Put(ctx, key, value, version)
}

// TestRefreshErrorEventWhenStoreFails: the server refuses the refresh,
// and the write of the result fails. The event of the refresh error is
// still written.
func TestRefreshErrorEventWhenStoreFails(t *testing.T) {
	fs := &putFailStore{}
	e := newTestEnv(t, func(r Request) (int, string) {
		fs.fail = true // the claim is written; the result write fails
		return 409, `{"error":"clone_suspected"}`
	})
	fs.MemState = e.store
	e.m.Store = fs
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0.Add(-3*24*time.Hour), 30))})
	e.m.Tick(context.Background())
	if got := e.reasons(); len(got) == 0 || got[len(got)-1] != ReasonCloneSuspected {
		t.Fatalf("events %v", got)
	}
	if !strings.Contains(e.logs.String(), "cannot store the refresh result") {
		t.Fatalf("the result write did not fail:\n%s", e.logs)
	}
}

func TestRefreshNetworkErrorAndTimeout(t *testing.T) {
	e := newTestEnv(t, nil)
	e.m.Client = &Client{URL: "http://127.0.0.1:1/v1/lease"}
	e.put(t, Stored{InstallID: install})
	e.m.Tick(context.Background())
	st := e.stored(t)
	if st.LastError != CodeNetwork || e.m.Status().State != StateNone {
		t.Fatalf("stored %+v status %+v", st, e.m.Status())
	}
	// A retry in 1 to 2 hours, not in the next day.
	if d := st.NextRefresh.Sub(e.now); d < time.Hour || d > 2*time.Hour {
		t.Fatalf("retry after %s", d)
	}
}

func TestRefreshOneInstanceOnly(t *testing.T) {
	var e *testEnv
	e = newTestEnv(t, func(r Request) (int, string) {
		return 200, `{"lease":"` + sign(t, devKey(), lease(2, r.LeaseID, e.now, 30)) + `"}`
	})
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0.Add(-3*24*time.Hour), 30))})
	// A second instance with the same store.
	m2 := Manager{Store: e.m.Store, Verifier: e.m.Verifier, Client: e.m.Client, LicenseID: e.m.LicenseID,
		Version: e.m.Version, Now: e.m.Now, Jitter: e.m.Jitter}
	var wg sync.WaitGroup
	for _, m := range []*Manager{e.m, &m2} {
		wg.Add(1)
		go func() { defer wg.Done(); m.Tick(context.Background()) }()
	}
	wg.Wait()
	if len(e.srv.reqs) != 1 {
		t.Fatalf("%d requests; want 1 (the claim)", len(e.srv.reqs))
	}
}

func TestNoLicenseIDNoRefresh(t *testing.T) {
	e := newTestEnv(t, func(Request) (int, string) { return 500, "" })
	e.m.LicenseID = ""
	e.m.Tick(context.Background())
	if len(e.srv.reqs) != 0 || e.m.Status().State != StateNone {
		t.Fatalf("reqs %d status %+v", len(e.srv.reqs), e.m.Status())
	}
	if e.stored(t).InstallID == "" {
		t.Fatal("no install ID was made")
	}
	if !strings.Contains(e.logs.String(), "degraded mode") {
		t.Fatalf("no warning:\n%s", e.logs)
	}
}

func TestForJob(t *testing.T) {
	e := newTestEnv(t, nil)
	e.m.Client = nil
	ctx := context.Background()
	if v := e.m.ForJob(ctx, 5); v.Degraded {
		t.Fatal("before the first load: no degraded mode")
	}
	e.m.Tick(ctx)
	// A new install: the first-install grace, warnings only.
	if s := e.m.Status(); s.State != StateNone || !s.Grace || s.Degraded {
		t.Fatalf("grace: %+v", s)
	}
	if v := e.m.ForJob(ctx, 5); v.Degraded {
		t.Fatalf("grace: %+v", v)
	}
	e.now = t0.Add(GracePeriod)
	e.m.Tick(ctx)
	v := e.m.ForJob(ctx, 5)
	if !v.Degraded || v.Reason != ReasonNone || !strings.Contains(v.Notice, "at most 2 runners") {
		t.Fatalf("none: %+v", v)
	}
	e.put(t, Stored{InstallID: e.stored(t).InstallID, Token: ""})
	l := lease(1, "", t0, 30)
	l.InstallID = e.stored(t).InstallID
	l.Orgs = []int64{99}
	st := e.stored(t)
	st.Token = sign(t, devKey(), l)
	e.put(t, st)
	e.m.Tick(ctx)
	// A valid lease: no degraded mode, also for an organization that is
	// not in orgs.
	if v := e.m.ForJob(ctx, 5); v.Degraded {
		t.Fatalf("valid: %+v", v)
	}
	e.now = t0.Add(31 * 24 * time.Hour)
	e.m.Tick(ctx)
	if v := e.m.ForJob(ctx, 5); !v.Degraded || v.Reason != ReasonExpired {
		t.Fatalf("expired: %+v", v)
	}
	// The organization 5 is in the stored list (the org_hashes) after the
	// next tick.
	e.m.Tick(ctx)
	if _, ok := e.stored(t).Orgs[5]; !ok {
		t.Fatalf("orgs %v", e.stored(t).Orgs)
	}
	var nilM *Manager
	if v := nilM.ForJob(ctx, 1); v.Degraded {
		t.Fatal("nil manager")
	}
}

func TestClientReplyForms(t *testing.T) {
	tok := sign(t, devKey(), lease(1, "", t0, 30))
	for _, c := range []struct {
		body string
		code int
		ok   bool
	}{
		{`{"lease":"` + tok + `"}`, 200, true},
		{tok, 200, true},
		{`{"code":"ended"}`, 403, false},
	} {
		hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.code)
			io.WriteString(w, c.body)
		}))
		got, code, err := Client{URL: hs.URL}.Refresh(context.Background(), Request{})
		hs.Close()
		if c.ok != (err == nil) || (c.ok && got != tok) || (!c.ok && code != CodeEnded) {
			t.Errorf("%s: %q %q %v", c.body, got, code, err)
		}
		if err != nil && strings.Contains(err.Error(), Prefix) {
			t.Errorf("token in the error")
		}
	}
}

// TestGoldenVector checks the verifier and the hashes against the vector
// of the license server (testdata/lease-v1.json, a copy of
// jobvm-licensing/testdata/lease-v1.json).
func TestGoldenVector(t *testing.T) {
	b, err := os.ReadFile("testdata/lease-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		PublicKeyB64URL string `json:"public_key_b64url"`
		PublicKeyHex    string `json:"public_key_hex"`
		Kid             string `json:"kid"`
		PayloadJSON     string `json:"payload_json"`
		Token           string `json:"token"`
		Invalid         []struct{ Name, Token string }
		HashExamples    []struct{ Field, Input, Sha256 string } `json:"hash_examples"`
	}
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	pub, err := base64.RawURLEncoding.DecodeString(g.PublicKeyB64URL)
	if err != nil || hex.EncodeToString(pub) != g.PublicKeyHex {
		t.Fatalf("key: %v", err)
	}
	v := Verifier{Keys: map[string]ed25519.PublicKey{g.Kid: pub}}
	l, err := v.Verify(g.Token)
	if err != nil {
		t.Fatalf("valid token: %v", err)
	}
	var want Lease
	if err := json.Unmarshal([]byte(g.PayloadJSON), &want); err != nil {
		t.Fatal(err)
	}
	if l.LeaseID != want.LeaseID || l.Prev != want.Prev || l.InstallID != want.InstallID || l.LicenseID != want.LicenseID ||
		!l.ExpiresAt.Equal(want.ExpiresAt) || l.Kid != g.Kid || l.JobLimit != want.JobLimit || l.ProjectHash != want.ProjectHash {
		t.Fatalf("payload %+v, want %+v", l, want)
	}
	// project_hash (optional in v1) binds the lease to the project of the
	// hash example "acme-ci-prod".
	if l.ProjectHash == "" || !l.ProjectMatches("acme-ci-prod", "") || l.ProjectMatches("other-project", "") {
		t.Fatalf("project_hash %q", l.ProjectHash)
	}
	if len(g.Invalid) != 5 {
		t.Fatalf("%d invalid tokens", len(g.Invalid))
	}
	for _, c := range g.Invalid {
		if _, err := v.Verify(c.Token); err == nil {
			t.Errorf("invalid token %s verifies", c.Name)
		}
	}
	if len(g.HashExamples) == 0 {
		t.Fatal("no hash examples")
	}
	for _, h := range g.HashExamples {
		lid, val, _ := strings.Cut(h.Input, ":")
		if got := Hash(lid, val); got != h.Sha256 {
			t.Errorf("%s: %s, want %s", h.Field, got, h.Sha256)
		}
		if h.Field == "org_hashes" {
			id, _ := strconv.ParseInt(val, 10, 64)
			if got := OrgHashes(lid, map[int64]time.Time{id: t0}, t0); len(got) != 1 || got[0] != h.Sha256 {
				t.Errorf("OrgHashes %v", got)
			}
		}
	}
}

// TestLostAnswerRetry: no answer for the first request; the retry with
// the same request gets the lease.
func TestLostAnswerRetry(t *testing.T) {
	var e *testEnv
	n := 0
	e = newTestEnv(t, func(r Request) (int, string) {
		n++
		if n == 1 {
			return 502, `{"error":"internal"}`
		}
		return 200, `{"lease":"` + sign(t, devKey(), lease(2, r.LeaseID, e.now, 30)) + `"}`
	})
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0.Add(-3*24*time.Hour), 30))})
	e.m.Tick(context.Background())
	if len(e.srv.reqs) != 2 || e.srv.reqs[0].LeaseID != e.srv.reqs[1].LeaseID || e.m.Status().Lease.LeaseID != id(2) {
		t.Fatalf("reqs %+v status %+v", e.srv.reqs, e.m.Status())
	}
}

// TestRateLimitedWaitsADay: on 429 the next try is in the next UTC day.
func TestRateLimitedWaitsADay(t *testing.T) {
	e := newTestEnv(t, func(Request) (int, string) { return 429, `{"error":"rate_limited"}` })
	e.put(t, Stored{InstallID: install})
	e.m.Tick(context.Background())
	st := e.stored(t)
	if st.LastError != CodeRateLimited || !st.NextRefresh.After(e.now.UTC().Truncate(24*time.Hour).Add(24*time.Hour)) {
		t.Fatalf("stored %+v", st)
	}
	if len(e.srv.reqs) != 1 {
		t.Fatalf("no retry on 429: %d", len(e.srv.reqs))
	}
}

// TestRefreshAfterEmergencyCode: after "jobvm license extend", the next
// refresh presents the lease_id of the emergency lease.
func TestRefreshAfterEmergencyCode(t *testing.T) {
	var e *testEnv
	e = newTestEnv(t, func(r Request) (int, string) {
		return 200, `{"lease":"` + sign(t, devKey(), lease(3, r.LeaseID, e.now, 30)) + `"}`
	})
	ctx := context.Background()
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0.Add(-31*24*time.Hour), 30))})
	v := testVerifier()
	if _, err := Install(ctx, e.store, "", v, sign(t, devKey(), lease(2, id(1), t0, 14)), t0, Chain, ""); err != nil {
		t.Fatal(err)
	}
	st := e.stored(t)
	st.NextRefresh = t0
	e.put(t, st)
	e.m.Tick(ctx)
	if len(e.srv.reqs) != 1 || e.srv.reqs[0].LeaseID != id(2) || e.m.Status().Lease.Prev != id(2) {
		t.Fatalf("reqs %+v", e.srv.reqs)
	}
}

// TestRefreshAfterClockAhead: a NextRefresh far in the future (written
// by a clock that was ahead) does not stop the refresh. Before, the
// controller waited until that time, and the lease expired first.
func TestRefreshAfterClockAhead(t *testing.T) {
	var e *testEnv
	e = newTestEnv(t, func(r Request) (int, string) {
		return 200, `{"lease":"` + sign(t, devKey(), lease(2, r.LeaseID, e.now, 30)) + `"}`
	})
	ctx := context.Background()
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0.Add(-2*24*time.Hour), 30)),
		NextRefresh: t0.Add(300 * 24 * time.Hour)})
	e.m.Tick(ctx)
	if len(e.srv.reqs) != 1 || e.m.Status().Lease.LeaseID != id(2) {
		t.Fatalf("reqs %+v, status %+v", e.srv.reqs, e.m.Status())
	}
	if st := e.stored(t); st.NextRefresh.After(e.now.Add(maxPlanAhead)) {
		t.Fatalf("next refresh %v", st.NextRefresh)
	}
	// A plan within the next 2 days still waits.
	e.m.Tick(ctx)
	if len(e.srv.reqs) != 1 {
		t.Fatalf("a second refresh: %d", len(e.srv.reqs))
	}
}

// TestDoctorResultNeverFails: gcp.license and hl.license are WARN at worst.
func TestDoctorResultNeverFails(t *testing.T) {
	v := testVerifier()
	valid := Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0, 30))}
	for name, c := range map[string]struct {
		st   Stored
		now  time.Time
		want provider.Status
	}{
		"none":    {Stored{InstallID: install}, t0, provider.Warn},
		"valid":   {valid, t0.Add(time.Hour), provider.Pass},
		"stale":   {valid, t0.Add(8 * 24 * time.Hour), provider.Warn},
		"expired": {valid, t0.Add(40 * 24 * time.Hour), provider.Warn},
	} {
		for _, refresh := range []bool{true, false} {
			r := DoctorResult(Evaluate(c.st, v, c.now, ""), refresh, "license_id")
			if r.Status != c.want || strings.Contains(r.Reason, Prefix) {
				t.Errorf("%s: %s %s", name, r.Status, r.Reason)
			}
		}
	}
}

// TestRefreshUserAgent: the header has no version. The body has it, as
// docs/license.md says.
func TestRefreshUserAgent(t *testing.T) {
	var got string
	hs := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.UserAgent() }))
	defer hs.Close()
	_, _, _ = Client{URL: hs.URL}.Refresh(context.Background(), Request{Version: "1.2.3"})
	if got != "jobvm-controller" {
		t.Errorf("User-Agent %q; want jobvm-controller", got)
	}
}
