// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGitHub serves two Apps (IDs 1 and 2). App 1 has installation 11 on
// "acme", App 2 has installation 21 on "acme". The runner list endpoint
// answers with the status and the headers that reply gives per installation.
type fakeGitHub struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	installs map[int64][]map[string]any // app id -> GET /app/installations
	tokenErr map[int64]int              // app id -> status of access_tokens
	reply    map[int64]func(w http.ResponseWriter)
	calls    []string // "inst:path" of runner calls
	listed   int      // GET /app/installations calls
}

func newFake(t *testing.T) *fakeGitHub {
	f := &fakeGitHub{t: t,
		installs: map[int64][]map[string]any{
			1: {{"id": 11, "account": map[string]any{"login": "acme"}}},
			2: {{"id": 21, "account": map[string]any{"login": "ACME"}}},
		},
		tokenErr: map[int64]int{},
		reply:    map[int64]func(http.ResponseWriter){},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func jwtIssuer(auth string) int64 {
	parts := strings.Split(strings.TrimPrefix(auth, "Bearer "), ".")
	if len(parts) != 3 {
		return 0
	}
	b, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iss string `json:"iss"`
	}
	json.Unmarshal(b, &c)
	id, _ := strconv.ParseInt(c.Iss, 10, 64)
	return id
}

func (f *fakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	auth := r.Header.Get("Authorization")
	switch {
	case r.Method == "GET" && r.URL.Path == "/app/installations":
		f.listed++
		json.NewEncoder(w).Encode(f.installs[jwtIssuer(auth)])
	case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/app/installations/"):
		app := jwtIssuer(auth)
		if code := f.tokenErr[app]; code != 0 {
			w.WriteHeader(code)
			fmt.Fprintf(w, `{"message":"error %d"}`, code)
			return
		}
		inst := installationInPath(r.URL.Path)
		json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("ghs-%d", inst), "expires_at": time.Now().Add(time.Hour)})
	case strings.HasSuffix(r.URL.Path, "/actions/runners"):
		inst, _ := strconv.ParseInt(strings.TrimPrefix(auth, "Bearer ghs-"), 10, 64)
		f.calls = append(f.calls, fmt.Sprintf("%d:%s", inst, r.URL.Path))
		if fn := f.reply[inst]; fn != nil {
			fn(w)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"runners": []any{}})
	default:
		f.t.Errorf("unexpected %s %s", r.Method, r.URL)
		w.WriteHeader(500)
	}
}

func (f *fakeGitHub) set(inst int64, fn func(w http.ResponseWriter)) {
	f.mu.Lock()
	f.reply[inst] = fn
	f.mu.Unlock()
}

func (f *fakeGitHub) lastCall() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return ""
	}
	return f.calls[len(f.calls)-1]
}

func ok(remaining int, reset time.Time) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
		w.Header().Set("X-RateLimit-Used", strconv.Itoa(5000-remaining))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.Header().Set("X-RateLimit-Resource", "core")
		json.NewEncoder(w).Encode(map[string]any{"runners": []any{}})
	}
}

type recObserver struct {
	mu      sync.Mutex
	reqs    []string
	limits  []string
	healths map[string]string
}

func (o *recObserver) GitHubRequest(_ context.Context, cred, method, path string, status int) {
	o.mu.Lock()
	o.reqs = append(o.reqs, fmt.Sprintf("%s %s %d", cred, method, status))
	o.mu.Unlock()
}

func (o *recObserver) GitHubRateLimit(_ context.Context, cred, owner string, inst int64, res, seq string, rem int64) {
	o.mu.Lock()
	o.limits = append(o.limits, fmt.Sprintf("%s %s %d %s %d", cred, owner, inst, res, rem))
	o.mu.Unlock()
}

func (o *recObserver) GitHubCredentialHealth(_ context.Context, cred, health string) {
	o.mu.Lock()
	if o.healths == nil {
		o.healths = map[string]string{}
	}
	o.healths[cred] = health
	o.mu.Unlock()
}

func twoApps(t *testing.T, f *fakeGitHub) (*Pool, *Client, *time.Time) {
	k1, _ := rsa.GenerateKey(rand.Reader, 2048)
	k2, _ := rsa.GenerateKey(rand.Reader, 2048)
	now := time.Now()
	clock := func() time.Time { return now }
	p := NewPool(
		Credential{Name: "jobvm-1", App: &App{AppID: 1, Key: k1, BaseURL: f.srv.URL}},
		Credential{Name: "jobvm-2", App: &App{AppID: 2, Key: k2, BaseURL: f.srv.URL}},
	)
	p.Now = clock
	sw := &Swappable{}
	sw.Set(p)
	return p, &Client{BaseURL: f.srv.URL, Tokens: sw, Now: clock}, &now
}

var acme = Target{Owner: "acme", InstallationID: 11} // the ID from the webhook of App 1

func TestPoolPicksMostRemaining(t *testing.T) {
	f := newFake(t)
	p, c, now := twoApps(t, f)
	obs := &recObserver{}
	p.Observer = obs
	reset := now.Add(30 * time.Minute)
	f.set(11, ok(100, reset))
	f.set(21, ok(4000, reset))
	ctx := context.Background()
	want := []string{"11", "21", "21"} // tie: first App; then the most remaining
	for i, w := range want {
		if _, err := c.FindRunner(ctx, acme, "x"); err != nil {
			t.Fatal(err)
		}
		if got := f.lastCall(); !strings.HasPrefix(got, w+":") {
			t.Errorf("call %d went to %s, want installation %s", i, got, w)
		}
	}
	if f.listed != 2 {
		t.Errorf("installation lists = %d, want 2 (one per App, cached)", f.listed)
	}
	st := p.Status()
	if len(st.Credentials) != 2 || !st.Credentials[0].Primary || st.Credentials[1].Primary {
		t.Fatalf("status %+v", st)
	}
	var inst InstallationStatus
	for _, in := range st.Credentials[1].Installations {
		if in.ID == 21 {
			inst = in
		}
	}
	if inst.Owner != "ACME" || len(inst.Buckets) != 1 || inst.Buckets[0].Remaining != 4000 || inst.Buckets[0].Limit != 5000 || !inst.Buckets[0].Reset.Equal(reset.Truncate(time.Second)) {
		t.Errorf("installation 21 = %+v", inst)
	}
	if len(st.Problems()) != 0 || st.Usable() != 2 {
		t.Errorf("problems %v", st.Problems())
	}
	obs.mu.Lock()
	defer obs.mu.Unlock()
	if !contains(obs.limits, "jobvm-2 ACME 21 core 4000") || !contains(obs.reqs, "jobvm-1 GET 200") || obs.healths["jobvm-2"] != "ok" {
		t.Errorf("observer: %v %v %v", obs.reqs, obs.limits, obs.healths)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestPoolSwapsOnRateLimit(t *testing.T) {
	f := newFake(t)
	p, c, now := twoApps(t, f)
	reset := now.Add(20 * time.Minute)
	f.set(11, func(w http.ResponseWriter) { // primary limit
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(403)
		w.Write([]byte(`{"message":"API rate limit exceeded for installation ID 11."}`))
	})
	f.set(21, ok(3000, reset))
	ctx := context.Background()
	if _, err := c.FindRunner(ctx, acme, "x"); err != nil {
		t.Fatalf("the retry with App 2 must work: %v", err)
	}
	if len(f.calls) != 2 || f.calls[0] != "11:/orgs/acme/actions/runners" || f.calls[1] != "21:/orgs/acme/actions/runners" {
		t.Errorf("calls %v", f.calls)
	}
	st := p.Status()
	c1 := st.Credentials[0]
	if c1.Health != HealthExhausted || !c1.Until.Equal(reset.Truncate(time.Second)) {
		t.Errorf("jobvm-1 = %s until %v, want exhausted until %v", c1.Health, c1.Until, reset)
	}
	if len(c1.LastCalls) == 0 || c1.LastCalls[len(c1.LastCalls)-1].Status != 403 {
		t.Errorf("last calls %+v", c1.LastCalls)
	}
	// The next call goes to App 2 at once.
	c.FindRunner(ctx, acme, "x")
	if len(f.calls) != 3 || f.calls[2][:3] != "21:" {
		t.Errorf("calls %v", f.calls)
	}
	// App 2 gets a secondary limit (429 with Retry-After): both are exhausted.
	f.set(21, func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
		w.Write([]byte(`{"message":"You have exceeded a secondary rate limit."}`))
	})
	_, err := c.FindRunner(ctx, acme, "x")
	if !IsRateLimited(err) || !IsStatus(err, 429) {
		t.Fatalf("want a rate-limit error, got %v", err)
	}
	n := len(f.calls)
	_, err = c.FindRunner(ctx, acme, "x")
	var ae *APIError
	if !IsRateLimited(err) || len(f.calls) != n {
		t.Fatalf("an exhausted pool must not call GitHub: %v, calls %d -> %d", err, n, len(f.calls))
	}
	if errorsAs(err, &ae); !ae.RetryAt.Equal(now.Add(time.Minute)) {
		t.Errorf("retry at %v, want the Retry-After time", ae.RetryAt)
	}
	if c2 := p.Status().Credentials[1]; c2.Health != HealthExhausted || !strings.Contains(c2.Reason, "secondary") {
		t.Errorf("jobvm-2 = %+v", c2)
	}
	// After the Retry-After time, App 2 is usable again.
	*now = now.Add(2 * time.Minute)
	f.set(21, ok(2000, reset))
	if _, err := c.FindRunner(ctx, acme, "x"); err != nil {
		t.Fatal(err)
	}
}

func errorsAs(err error, ae **APIError) bool {
	e, ok := err.(*APIError)
	*ae = e
	return ok
}

func TestPoolBrokenAndNotInstalled(t *testing.T) {
	f := newFake(t)
	p, c, _ := twoApps(t, f)
	ctx := context.Background()
	f.mu.Lock()
	f.tokenErr[1] = 401 // App 1: GitHub does not accept the JWT
	f.mu.Unlock()
	if _, err := c.FindRunner(ctx, acme, "x"); err != nil {
		t.Fatalf("App 2 must take the call: %v", err)
	}
	st := p.Status()
	if st.Credentials[0].Health != HealthBroken || !strings.Contains(st.Credentials[0].Reason, "401") {
		t.Errorf("jobvm-1 = %+v", st.Credentials[0])
	}
	if pr := st.Problems(); len(pr) != 1 || !strings.HasPrefix(pr[0], "jobvm-1: broken") {
		t.Errorf("problems %v", pr)
	}

	// App 2 loses its installation: 404 on access_tokens. App 1 is broken
	// too, so the pool uses it as the last resort and returns its error.
	f.mu.Lock()
	f.tokenErr[2] = 404
	f.mu.Unlock()
	p.creds[1].App.forget(21, "")
	_, err := c.FindRunner(ctx, acme, "x")
	if err == nil {
		t.Fatal("want an error")
	}
	if in := p.Status().Credentials[1].Installations; len(in) == 0 || in[len(in)-1].Health != HealthBroken {
		t.Errorf("installation 21 must be broken: %+v", in)
	}
}

func TestPoolOneAppNoInstallationList(t *testing.T) {
	f := newFake(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := NewPool(Credential{App: &App{AppID: 1, Key: key, BaseURL: f.srv.URL}})
	obs := &recObserver{}
	p.Observer = obs
	f.set(11, ok(4500, time.Now().Add(time.Hour)))
	c := &Client{BaseURL: f.srv.URL, Tokens: p}
	if _, err := c.FindRunner(context.Background(), acme, "x"); err != nil {
		t.Fatal(err)
	}
	if f.listed != 0 || f.lastCall() != "11:/orgs/acme/actions/runners" {
		t.Errorf("one App must use the webhook installation: listed %d, %s", f.listed, f.lastCall())
	}
	if p.Status().Credentials[0].Name != "app-1" || p.App() == nil {
		t.Error("default name or App()")
	}
	obs.mu.Lock()
	gotLimits := append([]string(nil), obs.limits...)
	obs.mu.Unlock()
	if !contains(gotLimits, "app-1 acme 11 core 4500") {
		t.Errorf("single-App rate-limit observer got %v, want owner acme", gotLimits)
	}
	if err := p.Refresh(context.Background()); err != nil || f.listed != 1 {
		t.Errorf("refresh: %v %d", err, f.listed)
	}
}

func TestPoolTokenAndReload(t *testing.T) {
	f := newFake(t)
	p := NewPool(Credential{Name: "dev", Token: "ghs-77"})
	c := &Client{BaseURL: f.srv.URL, Tokens: p}
	ctx := context.Background()
	if _, err := c.FindRunner(ctx, Target{Owner: "acme"}, "x"); err != nil || f.lastCall() != "77:/orgs/acme/actions/runners" {
		t.Fatalf("%v %s", err, f.lastCall())
	}
	if p.App() != nil || p.Status().Credentials[0].Kind != KindToken || p.Status().Credentials[0].Requests != 1 {
		t.Errorf("status %+v", p.Status())
	}
	// Reload keeps the state of a credential with the same name.
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p.Load([]Credential{{Name: "dev", Token: "ghs-77"}, {Name: "jobvm-1", App: &App{AppID: 1, Key: key, BaseURL: f.srv.URL}}})
	st := p.Status()
	if len(st.Credentials) != 2 || st.Credentials[0].Requests != 1 || !st.Credentials[1].Primary {
		t.Errorf("after reload %+v", st)
	}
	if _, err := p.Token(ctx, 11); err != nil {
		t.Errorf("Token: %v", err)
	}
}

func TestPoolNoCredential(t *testing.T) {
	f := newFake(t)
	p, c, _ := twoApps(t, f)
	_ = p
	_, err := c.FindRunner(context.Background(), Target{Owner: "other"}, "x")
	if err == nil || !strings.Contains(err.Error(), "no credential") {
		t.Errorf("want ErrNoCredential, got %v", err)
	}
}

func TestRateLimited(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	h := func(kv ...string) http.Header {
		x := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			x.Set(kv[i], kv[i+1])
		}
		return x
	}
	cases := []struct {
		status int
		h      http.Header
		msg    string
		want   bool
		at     time.Time
	}{
		{200, nil, "", false, time.Time{}},
		{404, nil, "", false, time.Time{}},
		{403, h("X-RateLimit-Remaining", "10"), "Resource not accessible by integration", false, time.Time{}},
		{403, h("X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "1800000600"), "API rate limit exceeded", true, time.Unix(1800000600, 0)},
		{429, h("Retry-After", "30"), "", true, now.Add(30 * time.Second)},
		{429, h("Retry-After", "0"), "", true, now.Add(time.Second)},
		{429, h("Retry-After", now.Add(10*time.Minute).UTC().Format(http.TimeFormat)), "", true, now.Add(10 * time.Minute)},
		{403, h("Retry-After", "60", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", "1800002400"), "API rate limit exceeded", true, time.Unix(1800002400, 0)},
		{403, h("X-RateLimit-Remaining", "12"), "You have exceeded a secondary rate limit", true, now.Add(time.Minute)},
		{403, h("X-RateLimit-Remaining", "12"), "You have triggered an abuse detection mechanism", true, now.Add(time.Minute)},
		{429, nil, "", true, now.Add(time.Minute)},
	}
	for i, c := range cases {
		got, at := rateLimited(c.status, c.h, c.msg, now)
		if got != c.want || !at.Equal(c.at) {
			t.Errorf("case %d: %v %v, want %v %v", i, got, at, c.want, c.at)
		}
	}
	b, ok := parseBucket("GET", "/repos/a/b/actions/jobs/1", h("X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "4989", "X-RateLimit-Used", "11",
		"X-RateLimit-Reset", "1795253957", "X-RateLimit-Resource", "core"), now)
	if !ok || b.Limit != 5000 || b.Remaining != 4989 || b.Used != 11 || b.Reset.Unix() != 1795253957 || b.Resource != "core" {
		t.Errorf("bucket %+v", b)
	}
	if _, ok := parseBucket("GET", "/repos/a/b/actions/jobs/1", http.Header{}, now); ok {
		t.Error("no headers must give ok=false")
	}
}

func TestOwnerOf(t *testing.T) {
	for in, want := range map[string]string{
		"/repos/acme/web/actions/runners":  "acme",
		"/orgs/my%2Dorg/actions/runners?x": "my-org",
		"/users/bob/installation":          "bob",
		"/app/installations":               "",
		"/repos":                           "",
	} {
		if got := ownerOf(in); got != want {
			t.Errorf("ownerOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// A task from a repository webhook has no installation ID. With one App,
// the pool reads the installation list once and finds the owner (any case).
func TestPoolOneAppNoInstallationID(t *testing.T) {
	f := newFake(t)
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := NewPool(Credential{App: &App{AppID: 1, Key: key, BaseURL: f.srv.URL}})
	c := &Client{BaseURL: f.srv.URL, Tokens: p}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, err := c.FindRunner(ctx, Target{Owner: "AcMe"}, "x"); err != nil {
			t.Fatal(err)
		}
	}
	if f.listed != 1 || f.lastCall() != "11:/orgs/AcMe/actions/runners" {
		t.Errorf("listed %d, %s", f.listed, f.lastCall())
	}
	// An unknown owner reads the list at most once a minute.
	for i := 0; i < 3; i++ {
		if _, err := c.FindRunner(ctx, Target{Owner: "other"}, "x"); !errors.Is(err, ErrNoCredential) {
			t.Fatalf("want ErrNoCredential, got %v", err)
		}
	}
	if f.listed != 1 {
		t.Errorf("listed %d times, want 1", f.listed)
	}
}

// Pool.Load replaces Credential structs in place for an existing App
// while requests run concurrently; under -race this must not race.
func TestPoolLoadConcurrent(t *testing.T) {
	f := newFake(t)
	k1, _ := rsa.GenerateKey(rand.Reader, 2048)
	k2, _ := rsa.GenerateKey(rand.Reader, 2048)
	p := NewPool(Credential{Name: "jobvm-1", App: &App{AppID: 1, Key: k1, BaseURL: f.srv.URL}})
	p.Observer = &recObserver{}
	c := &Client{BaseURL: f.srv.URL, Tokens: p}
	ctx := context.Background()

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 30 {
			_, _ = c.FindRunner(ctx, acme, "x")
		}
	}()
	go func() {
		defer wg.Done()
		for range 30 {
			_, _ = p.Token(ctx, 11)
			_ = p.Status()
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 20 {
			creds := []Credential{{Name: "jobvm-1", App: &App{AppID: 1, Key: k1, BaseURL: f.srv.URL}}}
			if i%2 == 1 {
				creds = append(creds, Credential{Name: "jobvm-2", App: &App{AppID: 2, Key: k2, BaseURL: f.srv.URL}})
			}
			p.Load(creds)
		}
	}()
	wg.Wait()
}

// On cold start, concurrent calls wait for the in-flight installation
// list instead of failing with ErrNoCredential, and Status does not
// falsely report HealthBroken while the list call is in flight.
func TestPoolRefreshColdStartConcurrent(t *testing.T) {
	k1, _ := rsa.GenerateKey(rand.Reader, 2048)
	k2, _ := rsa.GenerateKey(rand.Reader, 2048)
	gate := make(chan struct{})
	started := make(chan struct{}, 2)
	var listedMu sync.Mutex
	listed := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		switch {
		case r.Method == "GET" && r.URL.Path == "/app/installations":
			listedMu.Lock()
			listed++
			n := listed
			listedMu.Unlock()
			if n == 1 {
				started <- struct{}{}
				<-gate
			}
			app := jwtIssuer(auth)
			id := int64(11)
			if app == 2 {
				id = 21
			}
			json.NewEncoder(w).Encode([]map[string]any{{"id": id, "account": map[string]any{"login": "acme"}}})
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/app/installations/"):
			inst := installationInPath(r.URL.Path)
			json.NewEncoder(w).Encode(map[string]any{"token": fmt.Sprintf("ghs-%d", inst), "expires_at": time.Now().Add(time.Hour)})
		case strings.HasSuffix(r.URL.Path, "/actions/runners"):
			json.NewEncoder(w).Encode(map[string]any{"runners": []any{}})
		default:
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()

	p := NewPool(
		Credential{Name: "jobvm-1", App: &App{AppID: 1, Key: k1, BaseURL: srv.URL}},
		Credential{Name: "jobvm-2", App: &App{AppID: 2, Key: k2, BaseURL: srv.URL}},
	)
	c := &Client{BaseURL: srv.URL, Tokens: p}
	ctx := context.Background()
	tgt := Target{Owner: "acme"} // InstallationID 0: relies on installation list

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err := c.FindRunner(ctx, tgt, "x")
		errs <- err
	}()
	<-started

	// While refresh is in flight, Status must not falsely report broken.
	for _, cs := range p.Status().Credentials {
		if cs.Health == HealthBroken {
			t.Errorf("%s reported broken during cold-start refresh: %+v", cs.Name, cs)
		}
	}

	// Start concurrent callers while refresh is still blocked.
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := c.FindRunner(ctx, tgt, "x")
			errs <- err
		}()
	}
	time.Sleep(10 * time.Millisecond)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent cold-start call failed: %v", err)
		}
	}
	listedMu.Lock()
	gotListed := listed
	listedMu.Unlock()
	if gotListed != 2 {
		t.Errorf("GET /app/installations calls = %d, want 2 (one per App)", gotListed)
	}
}

// The pool skips a credential whose core read sequence has 0 calls left
// until reset, never shrinks st.until on a shorter concurrent rate limit,
// and returns the earliest RetryAt when all credentials are exhausted.
func TestPoolZeroRemainingAndSoonestRetryAt(t *testing.T) {
	f := newFake(t)
	_, c, now := twoApps(t, f)
	ctx := context.Background()

	// App 1 answers 200 OK with 0 calls left until now+40m.
	r1 := now.Add(40 * time.Minute).Truncate(time.Second)
	r2 := now.Add(5 * time.Minute).Truncate(time.Second)
	f.set(11, ok(0, r1))
	f.set(21, func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(r2.Unix(), 10))
		w.WriteHeader(403)
		w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	// Call 1 goes to App 1 (tie: first App), leaves App 1 at 0 remaining.
	if _, err := c.FindRunner(ctx, acme, "x"); err != nil {
		t.Fatal(err)
	}
	// Call 2 must skip App 1 (0 remaining) and try App 2 (unknown=5000).
	// App 2 returns 403 until r2 (5m). Both are now exhausted; soonest is r2 (5m).
	_, err := c.FindRunner(ctx, acme, "x")
	var ae *APIError
	if !IsRateLimited(err) || !errors.As(err, &ae) || !ae.RetryAt.Equal(r2) {
		t.Fatalf("call 2: err=%v, want rate limit until %v", err, r2)
	}
	n := len(f.calls)
	// Call 3 must NOT call GitHub (App 1 has 0 remaining, App 2 exhausted until r2).
	_, err = c.FindRunner(ctx, acme, "x")
	if !IsRateLimited(err) || len(f.calls) != n || !errors.As(err, &ae) || !ae.RetryAt.Equal(r2) {
		t.Fatalf("call 3: err=%v calls=%d->%d, want no call and retry at %v", err, n, len(f.calls), r2)
	}

	// Reset pool to test: App 2 already exhausted until now+5m, App 1 hits 403 until now+50m.
	// Pool.do must return RetryAt = now+5m (soonest), not now+50m (last).
	f2 := newFake(t)
	p2, c2, now2 := twoApps(t, f2)
	rShort := now2.Add(5 * time.Minute).Truncate(time.Second)
	rLong := now2.Add(50 * time.Minute).Truncate(time.Second)
	f2.set(11, func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(rLong.Unix(), 10))
		w.WriteHeader(403)
		w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	f2.set(21, func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(rShort.Unix(), 10))
		w.WriteHeader(403)
		w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	// Both get rate-limited in one Pool.do: App 1 (50m), then App 2 (5m) -> 5m.
	_, err = c2.FindRunner(ctx, acme, "x")
	if !errors.As(err, &ae) || !ae.RetryAt.Equal(rShort) {
		t.Fatalf("50m then 5m: got %v, want RetryAt %v", err, rShort)
	}
	// Concurrent shorter RetryAt (1m) on App 1 must NOT shrink st.until (50m).
	p2.mu.Lock()
	cs1 := p2.creds[0]
	p2.mu.Unlock()
	p2.record(cs1, 11, "GET", "/orgs/acme/actions/runners", 429,
		http.Header{"Retry-After": {"60"}}, &APIError{Status: 429, RateLimited: true, RetryAt: now2.Add(time.Minute)})
	p2.mu.Lock()
	gotUntil := cs1.inst[11].until
	p2.mu.Unlock()
	if !gotUntil.Equal(rLong) {
		t.Errorf("st.until shrunk to %v, want %v", gotUntil, rLong)
	}
	// Reverse order: App 1 exhausted until 5m, App 2 hits 403 until 50m -> must still return 5m.
	f3 := newFake(t)
	_, c3, now3 := twoApps(t, f3)
	rA := now3.Add(5 * time.Minute).Truncate(time.Second)
	rB := now3.Add(50 * time.Minute).Truncate(time.Second)
	f3.set(11, func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(rA.Unix(), 10))
		w.WriteHeader(403)
		w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	f3.set(21, func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(rB.Unix(), 10))
		w.WriteHeader(403)
		w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	_, err = c3.FindRunner(ctx, acme, "x")
	if !errors.As(err, &ae) || !ae.RetryAt.Equal(rA) {
		t.Fatalf("5m then 50m: got %v, want RetryAt %v", err, rA)
	}
}

// Three Apps: the pool uses the third one. One call makes at most two tries,
// so a call that finds two new limits fails, and the next one goes to the
// third App at once.
func TestPoolThreeApps(t *testing.T) {
	f := newFake(t)
	p, c, now := twoApps(t, f)
	k3, _ := rsa.GenerateKey(rand.Reader, 2048)
	f.installs[3] = []map[string]any{{"id": 31, "account": map[string]any{"login": "acme"}}}
	creds := []Credential{p.creds[0].Credential, p.creds[1].Credential, {Name: "jobvm-3", Slug: "jobvm-3", App: &App{AppID: 3, Key: k3, BaseURL: f.srv.URL}}}
	p.Load(creds)
	reset := now.Add(20 * time.Minute)
	limited := func(w http.ResponseWriter) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.WriteHeader(403)
		w.Write([]byte(`{"message":"API rate limit exceeded."}`))
	}
	f.set(11, limited)
	f.set(21, limited)
	f.set(31, ok(3000, reset))
	ctx := context.Background()
	if _, err := c.FindRunner(ctx, acme, "x"); !IsRateLimited(err) || len(f.calls) != 2 {
		t.Fatalf("two new limits in one call: %v, calls %v", err, f.calls)
	}
	if _, err := c.FindRunner(ctx, acme, "x"); err != nil || !strings.HasPrefix(f.lastCall(), "31:") || len(f.calls) != 3 {
		t.Fatalf("the third App: %v, calls %v", err, f.calls)
	}
	v := p.Status().AppPool("https://github.example", nil)
	if len(v.Apps) != 3 || v.Boosters() != 2 || !v.Apps[0].Primary || len(v.Owners) != 1 || v.Owners[0].Remaining != 3000 || v.Owners[0].Apps != 3 || v.Advice != AdviceFine {
		t.Errorf("view %+v", v)
	}
	if low := v.Lowest(); low == nil || !strings.EqualFold(low.Owner, "acme") {
		t.Errorf("lowest %+v", low)
	}
	// After the reset, the old values are not the budget.
	*now = now.Add(30 * time.Minute)
	if v = p.Status().AppPool("", nil); v.Owners[0].Read != 0 || v.Advice != AdviceUnknown {
		t.Errorf("after the reset: %+v", v)
	}
}
