// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Elastic-2.0

package license

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// signRaw signs any payload with the test key.
func signRaw(payload string) string {
	b := []byte(payload)
	return Prefix + base64.RawURLEncoding.EncodeToString(b) + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(devKey(), b))
}

// Each payload rule refuses a lease with a good signature.
func TestVerifyPayloadRules(t *testing.T) {
	v := testVerifier()
	good := lease(2, id(1), t0, 30)
	good.ProjectHash = Hash("lic-1", "p")
	if _, err := v.Verify(sign(t, devKey(), good)); err != nil {
		t.Fatalf("good lease: %v", err)
	}
	if _, err := v.Verify("\n " + sign(t, devKey(), good) + " \n"); err != nil {
		t.Fatalf("good lease with spaces around it (a file): %v", err)
	}
	for name, change := range map[string]func(*Lease){
		"version 0":                func(l *Lease) { l.V = 0 },
		"version 2":                func(l *Lease) { l.V = 2 },
		"lease_id not hex":         func(l *Lease) { l.LeaseID = strings.Repeat("x", 32) },
		"lease_id too short":       func(l *Lease) { l.LeaseID = "00" },
		"no lease_id":              func(l *Lease) { l.LeaseID = "" },
		"prev not hex":             func(l *Lease) { l.Prev = "x" },
		"no install_id":            func(l *Lease) { l.InstallID = "" },
		"unknown tier":             func(l *Lease) { l.Tier = "gold" },
		"negative job limit":       func(l *Lease) { l.JobLimit = -1 },
		"no issued_at":             func(l *Lease) { l.IssuedAt = time.Time{} },
		"no expires_at":            func(l *Lease) { l.ExpiresAt = time.Time{} },
		"expires at issued_at":     func(l *Lease) { l.ExpiresAt = l.IssuedAt },
		"expires before issued_at": func(l *Lease) { l.ExpiresAt = l.IssuedAt.Add(-time.Hour) },
		"project_hash not hex":     func(l *Lease) { l.ProjectHash = strings.Repeat("x", 64) },
		"project_hash too short":   func(l *Lease) { l.ProjectHash = "00" },
		"project_hash upper case":  func(l *Lease) { l.ProjectHash = strings.Repeat("AB", 32) },
	} {
		l := good
		change(&l)
		got, err := v.Verify(sign(t, devKey(), l))
		if !errors.Is(err, ErrPayload) || got.LeaseID != "" {
			t.Errorf("%s: lease %q, error %v; want ErrPayload and no lease", name, got.LeaseID, err)
		}
	}
	first := lease(1, "", t0, 30)
	if _, err := v.Verify(sign(t, devKey(), first)); err != nil {
		t.Errorf("a first lease with no prev: %v", err)
	}
}

// A token with a wrong form, key or signature is refused with its error.
func TestVerifyTokenForm(t *testing.T) {
	v := testVerifier()
	tok := sign(t, devKey(), lease(1, "", t0, 30))
	p := strings.Split(tok, ".")
	short := testVerifier()
	short.Keys = map[string]ed25519.PublicKey{"dev-0": devKey().Public().(ed25519.PublicKey)[:31]}
	for name, c := range map[string]struct {
		v     Verifier
		token string
		want  error
	}{
		"no prefix":            {v, p[1] + "." + p[2], ErrFormat},
		"no signature part":    {v, p[0] + "." + p[1], ErrFormat},
		"a part too much":      {v, tok + ".x", ErrFormat},
		"payload not base64":   {v, p[0] + ".!." + p[2], ErrFormat},
		"signature not base64": {v, p[0] + "." + p[1] + ".!", ErrFormat},
		"signature too short":  {v, p[0] + "." + p[1] + "." + p[2][:20], ErrFormat},
		"payload not JSON":     {v, signRaw("x"), ErrPayload},
		"no kid":               {v, signRaw(`{"v":1}`), ErrUnknownKey},
		"unknown kid":          {v, signRaw(`{"v":1,"kid":"k9"}`), ErrUnknownKey},
		"a key of a bad size":  {short, tok, ErrUnknownKey},
	} {
		if l, err := c.v.Verify(c.token); !errors.Is(err, c.want) || l.LeaseID != "" {
			t.Errorf("%s: lease %q, error %v; want %v", name, l.LeaseID, err, c.want)
		}
	}
}

// The IDs of a lease that does not verify are used only when they have
// their form.
func TestPeekIDs(t *testing.T) {
	enc := func(s string) string { return Prefix + base64.RawURLEncoding.EncodeToString([]byte(s)) + ".x" }
	for payload, ok := range map[string]bool{
		`{"lease_id":"` + id(1) + `","license_id":"lic-1"}`: true,
		`{"lease_id":"` + id(1) + `","license_id":""}`:      false,
		`{"lease_id":"x","license_id":"lic-1"}`:             false,
		`{"lease_id":"00","license_id":"lic-1"}`:            false,
		`{"lease_id":"` + id(1) + `","license_id":"lic-1"`:  false,
	} {
		lid, lic, got := peekIDs(enc(payload))
		if got != ok || (lid != "") != ok || (lic != "") != ok {
			t.Errorf("%s: %q %q %v, want ok %v", payload, lid, lic, got, ok)
		}
	}
	if _, _, ok := peekIDs("jvl1.bm8"); ok {
		t.Error("a token with no signature part: ok")
	}
}

// A public key that is not a key is an error, not a key that is ignored.
func TestParseKeys(t *testing.T) {
	good := base64.StdEncoding.EncodeToString(devKey().Public().(ed25519.PublicKey))
	keys, err := ParseKeys(map[string]string{"a": good})
	if err != nil || !slices.Equal(keys["a"], devKey().Public().(ed25519.PublicKey)) {
		t.Fatalf("good key: %v %v", keys, err)
	}
	for name, s := range map[string]string{"not base64": "!", "31 bytes": base64.StdEncoding.EncodeToString(make([]byte, 31)), "empty": ""} {
		if keys, err := ParseKeys(map[string]string{"a": s}); err == nil || keys != nil {
			t.Errorf("%s: %v, %v", name, keys, err)
		}
	}
}

// Two instances saw at the same time that the refresh is due. Only the
// first one that claims it sends a request: a second request with the
// same lease looks like a clone of the install to the license server.
func TestRefreshClaimedByAnotherInstance(t *testing.T) {
	var e *testEnv
	e = newTestEnv(t, func(r Request) (int, string) {
		return 200, `{"lease":"` + sign(t, devKey(), lease(2, r.LeaseID, e.now, 30)) + `"}`
	})
	ctx := context.Background()
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0.Add(-48*time.Hour), 30)), NextRefresh: t0})
	if _, err := e.m.claim(ctx, e.now); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	if st := e.stored(t); !st.NextRefresh.Equal(e.now.Add(claimFor)) {
		t.Fatalf("next refresh %s after a claim, want %s", st.NextRefresh, e.now.Add(claimFor))
	}
	if _, err := e.m.claim(ctx, e.now); !errors.Is(err, errNotDue) {
		t.Fatalf("second claim: %v, want errNotDue", err)
	}
	e.m.refresh(ctx) // the other instance: it saw "due" before the claim
	if len(e.srv.reqs) != 0 {
		t.Fatalf("%d requests while another instance has the claim", len(e.srv.reqs))
	}
	// The instance with the claim stopped: another one tries later.
	e.now = e.now.Add(claimFor)
	e.m.refresh(ctx)
	if len(e.srv.reqs) != 1 || e.stored(t).LastError != "" {
		t.Fatalf("%d requests after the claim ended, want 1", len(e.srv.reqs))
	}
}

// Without a stored state that can be read and written, no request goes out.
func TestRefreshNeedsTheClaim(t *testing.T) {
	e := newTestEnv(t, func(Request) (int, string) { return 500, "" })
	fail := &putFailStore{MemState: e.store}
	fail.fail = true
	e.m.Store = fail
	e.m.refresh(context.Background())
	if len(e.srv.reqs) != 0 {
		t.Fatalf("%d requests with no claim", len(e.srv.reqs))
	}
}

// The newest time that the controller saw goes into the state while the
// controller runs. Then a clock that goes back does not make an expired
// lease or the first-install grace valid again.
func TestRunningControllerSavesNewestTime(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t, nil)
	e.m.Client = nil
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0, 10)), NewestSeen: t0})
	e.now = t0.Add(11 * 24 * time.Hour)
	e.m.Tick(ctx)
	if s := e.m.Status(); s.State != StateExpired {
		t.Fatalf("after 11 days: %s", s.State)
	}
	e.now = t0.Add(24 * time.Hour) // the operator sets the clock back
	e.m.Tick(ctx)
	if s := e.m.Status(); s.State != StateExpired || !s.ClockBehind || !strings.Contains(s.Why, "clock is behind") {
		t.Fatalf("after the clock went back: %+v", s)
	}
	if got := e.stored(t).NewestSeen; !got.Equal(t0.Add(11 * 24 * time.Hour)) {
		t.Fatalf("newest seen %s: it went back", got)
	}

	// The same for the grace of an install with no lease.
	g := newTestEnv(t, nil)
	g.m.Client = nil
	g.m.Tick(ctx)
	if s := g.m.Status(); !s.Grace || s.Degraded {
		t.Fatalf("new install: %+v", s)
	}
	g.now = t0.Add(GracePeriod)
	g.m.Tick(ctx)
	g.now = t0.Add(time.Hour)
	g.m.Tick(ctx)
	if s := g.m.Status(); s.Grace || !s.Degraded {
		t.Fatalf("grace again after the clock went back: %+v", s)
	}
}

// A small difference of the clocks of two instances is not "behind".
func TestClockBehindLimit(t *testing.T) {
	for d, want := range map[time.Duration]bool{0: false, 5 * time.Minute: false, 5*time.Minute + time.Second: true} {
		s := Evaluate(Stored{NewestSeen: t0.Add(d)}, testVerifier(), t0, "")
		if s.ClockBehind != want || !s.Now.Equal(t0.Add(d)) {
			t.Errorf("newest time %s ahead: behind %v, now %s", d, s.ClockBehind, s.Now)
		}
	}
}

// The account window and the account limit, at their borders.
func TestOrgLimits(t *testing.T) {
	day := t0.Truncate(24 * time.Hour)
	now := day.Add(OrgWindow)
	orgs := MergeOrgs(map[int64]time.Time{1: day, 2: day.Add(-time.Second)}, nil, now)
	if _, ok := orgs[1]; !ok || len(orgs) != 1 {
		t.Fatalf("the window: %v, want account 1 only", orgs)
	}
	if h := OrgHashes("lic-1", map[int64]time.Time{1: day, 2: day.Add(-time.Second)}, now); !slices.Equal(h, []string{Hash("lic-1", "1")}) {
		t.Fatalf("hashes in the window: %v", h)
	}
	// An older time of an account does not replace a newer one.
	if got := MergeOrgs(map[int64]time.Time{1: day}, map[int64]time.Time{1: day.Add(-48 * time.Hour)}, day)[1]; !got.Equal(day) {
		t.Fatalf("account 1 at %s, want %s", got, day)
	}
	// The newest MaxOrgs accounts stay. With the same day, the lowest IDs.
	many := map[int64]time.Time{}
	for i := range int64(MaxOrgs + 5) {
		many[i+1] = day
	}
	many[1], many[2] = day.Add(-24*time.Hour), day.Add(-48*time.Hour)
	got := MergeOrgs(many, nil, day)
	if len(got) != MaxOrgs {
		t.Fatalf("%d accounts, want %d", len(got), MaxOrgs)
	}
	for _, id := range []int64{1, 2, MaxOrgs + 3, MaxOrgs + 4, MaxOrgs + 5} {
		if _, ok := got[id]; ok {
			t.Errorf("account %d stays", id)
		}
	}
	h := OrgHashes("lic-1", many, day)
	if len(h) != MaxOrgs || !slices.IsSorted(h) {
		t.Fatalf("%d hashes, sorted %v", len(h), slices.IsSorted(h))
	}
}

// A state store that fails keeps the accounts of the jobs for the next
// tick, with the newest time of each one.
func TestAccountsStayWhenTheStoreFails(t *testing.T) {
	e := newTestEnv(t, nil)
	e.m.Client = nil
	fail := &putFailStore{MemState: e.store}
	e.m.Store, fail.fail = fail, true
	e.m.Note(42)
	e.m.Note(0) // no account
	if _, err := e.m.Load(context.Background()); err == nil {
		t.Fatal("no error of the store")
	}
	fail.fail = false
	if _, err := e.m.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	orgs := e.stored(t).Orgs
	if len(orgs) != 1 || orgs[42].IsZero() {
		t.Fatalf("accounts %v, want 42 only", orgs)
	}
}

// License commands: a state that cannot be read is an error, and it is
// not replaced.
func TestInstallAndReadErrors(t *testing.T) {
	ctx := context.Background()
	tok := sign(t, devKey(), lease(1, "", t0, 30))
	st := &provider.MemState{}
	if err := st.Put(ctx, StateKey(""), []byte("{"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := Install(ctx, st, "", testVerifier(), tok, t0, ChainOrNew, ""); !errors.Is(err, ErrBadState) {
		t.Errorf("install on a bad state: %v", err)
	}
	if b, _, _ := st.Get(ctx, StateKey("")); string(b) != "{" {
		t.Errorf("the bad state was replaced: %s", b)
	}
	if s, err := Read(ctx, &failStore{}, "", testVerifier(), t0, ""); err == nil {
		t.Errorf("read of a store that fails: %+v", s)
	}
}

// Accept with an empty prev (a new chain) needs ChainOrNew. An install
// ID from the lease needs it too.
func TestAcceptModes(t *testing.T) {
	v := testVerifier()
	first, second := sign(t, devKey(), lease(1, "", t0, 30)), sign(t, devKey(), lease(2, "", t0, 30))
	other := sign(t, devKey(), lease(3, id(9), t0, 30))
	have := Stored{InstallID: install, Token: first, LastError: CodeNetwork}
	for name, c := range map[string]struct {
		st    Stored
		token string
		mode  AcceptMode
		want  error
	}{
		"new chain, refresh":            {have, second, Chain, ErrChain},
		"new chain, install":            {have, second, ChainOrNew, nil},
		"wrong prev, install":           {have, other, ChainOrNew, ErrChain},
		"no install ID, refresh":        {Stored{}, second, Chain, ErrInstall},
		"no install ID, install":        {Stored{}, second, ChainOrNew, nil},
		"another install ID, install":   {Stored{InstallID: "x"}, second, ChainOrNew, ErrInstall},
		"no lease before, a prev is ok": {Stored{InstallID: install}, other, Chain, nil},
	} {
		out, _, err := Accept(c.st, v, c.token, t0.Add(time.Hour), c.mode, "")
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
			continue
		}
		if err != nil {
			if out.Token != c.st.Token || out.LastError != c.st.LastError {
				t.Errorf("%s: a refused lease changed the state", name)
			}
			continue
		}
		if out.Token != c.token || out.InstallID != install || !out.LastAccepted.Equal(t0.Add(time.Hour)) || out.LastError != "" {
			t.Errorf("%s: stored %+v", name, out)
		}
	}
}

// Without a project (home lab) the refresh sends the hash of the install ID.
func TestRefreshProjectHashHomeLab(t *testing.T) {
	e := newTestEnv(t, func(Request) (int, string) { return 404, `{"error":"unknown"}` })
	e.m.Project = ""
	e.put(t, Stored{InstallID: install})
	e.m.Tick(context.Background())
	if len(e.srv.reqs) != 1 || e.srv.reqs[0].ProjectHash != Hash("lic-1", install) {
		t.Fatalf("requests %+v", e.srv.reqs)
	}
}

// The URL rules: a URL that does not parse and a URL with no host are
// refused, so the license ID goes only to a named https server.
func TestCheckURLForms(t *testing.T) {
	for _, u := range []string{"", "https://", "https:///v1/lease", "https://a b/", "://x", "https://%zz/"} {
		if err := CheckURL(u); err == nil {
			t.Errorf("CheckURL(%q): no error", u)
		}
	}
}

// An HTTP error with a lease in its body is an error. HTTP 429 with no
// body is rate_limited: the next try is on the next day.
func TestRefreshHTTPStatus(t *testing.T) {
	tok := sign(t, devKey(), lease(1, "", t0, 30))
	for _, c := range []struct {
		code int
		body string
		want string
	}{
		{200, tok, ""},
		{500, `{"lease":"` + tok + `"}`, "http_500"},
		{302, tok, "http_302"},
		{429, "", CodeRateLimited},
		{428, "", "http_428"},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.code)
			_, _ = w.Write([]byte(c.body))
		}))
		got, code, err := Client{URL: s.URL}.Refresh(context.Background(), Request{})
		s.Close()
		if code != c.want || (err == nil) != (c.want == "") || (got != "") != (c.want == "") {
			t.Errorf("HTTP %d %.20q: token %v, code %q, err %v; want code %q", c.code, c.body, got != "", code, err, c.want)
		}
	}
	for code, want := range map[string]bool{CodeNetwork: true, "http_500": true, CodeBadLease: false, CodeChain: false, CodeRateLimited: false} {
		if retryable(code) != want {
			t.Errorf("retryable(%s) = %v", code, !want)
		}
	}
}

// Generated IDs are UUIDs of version 4.
func TestNewInstallIDForm(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	for range 50 {
		if s := NewInstallID(); !re.MatchString(s) {
			t.Fatalf("install ID %q", s)
		}
	}
}

// A nil manager (the license is off) and a state change event.
func TestStateEventDetails(t *testing.T) {
	var none *Manager
	none.Note(1)
	none.Tick(context.Background())
	if s := none.Status(); s.State != "" || s.Degraded {
		t.Fatalf("nil manager: %+v", s)
	}
	if v := none.ForJob(context.Background(), 1); v.Degraded {
		t.Fatalf("nil manager: %+v", v)
	}
	e := newTestEnv(t, nil)
	e.m.Client = nil
	e.put(t, Stored{InstallID: install, Token: sign(t, devKey(), lease(1, "", t0, 10))})
	e.m.Tick(context.Background())
	e.now = t0.Add(10 * 24 * time.Hour)
	e.m.Tick(context.Background())
	evs := e.evs.Events()
	if len(evs) != 2 {
		t.Fatalf("%d events, want 2", len(evs))
	}
	b, _ := json.Marshal(evs[1].Details)
	for _, want := range []string{`"install_id":"` + install + `"`, `"lease_id":"` + id(1) + `"`, `"tier":"growth"`, `"from":"valid"`, `"expires_at":"2026-11-11T10:00:00Z"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("event details %s: no %s", b, want)
		}
	}
	if strings.Contains(string(b), "grace") || strings.Contains(string(b), "bad_state") {
		t.Errorf("event details %s", b)
	}
}
