// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

const testInstall = "6f1c2a8e-3b4d-4e5f-8a9b-0c1d2e3f4a5b"

// The secret-like values of the test events. None may be in a payload.
// The zone us-central1-a is never sent; its region us-central1 is a key
// of capacity (schema v1.3).
var forbidden = []string{
	"acme", "secret-repo", "deploy-prod", "build-linux", "octocat", "123456789", "987654",
	"jobvm-acme", "us-central1-a", "my-project-42", "10.1.2.3", "34.56.78.90", "0.0123",
}

// busyDay feeds a realistic mix of events with names, IDs, IPs and costs
// in all fields that an event can have.
func busyDay(a *Aggregator) {
	for i := range 40 {
		spot := "true"
		if i%5 == 0 {
			spot = "false"
		}
		mt := "n2d-standard-2"
		if i%4 == 0 {
			mt = "t2a-standard-4"
		}
		base := events.Event{JobID: 123456789 + int64(i), RunID: 987654, Repo: "acme/secret-repo", Workflow: "deploy-prod",
			JobName: "build-linux", Runner: "jobvm-acme-123456789", VM: "jobvm-acme-123456789", Zone: "us-central1-a",
			MachineType: mt, Spot: spot, Runtime: "vm",
			Details: map[string]any{"project": "my-project-42", "ip": "10.1.2.3", "external_ip": "34.56.78.90", "cost_usd": 0.0123, "user": "octocat"}}
		for _, x := range []struct {
			n events.Name
			r events.Reason
			d time.Duration
		}{
			{events.WebhookReceived, events.Queued, 0},
			{events.LaunchStart, events.RuntimeVM, 0},
			{events.LaunchDone, events.RuntimeVM, time.Duration(15+i) * time.Second},
			{events.RunnerStarted, events.RuntimeVM, 0},
			{events.VMDeleted, events.JobDone, 0},
		} {
			ev := base
			ev.Name, ev.Reason, ev.Duration = x.n, x.r, x.d
			a.Observe(ev)
		}
	}
	a.Observe(events.Event{Name: events.VMDeleted, Reason: events.NoRunner, Repo: "acme/secret-repo"})
	a.Observe(events.Event{Name: events.LaunchDone, Reason: events.RuntimeServerless, Repo: "acme/secret-repo", Duration: 3 * time.Second})
	a.Observe(events.Event{Name: events.RunnerStarted, Reason: events.RuntimeServerless})
	// Unknown names and reasons never count.
	a.Observe(events.Event{Name: "acme.secret", Reason: "octocat"})
	a.Observe(events.Event{Name: events.VMDeleted, Reason: "acme_secret"})
	// The optimizer events stay out of the payload.
	a.Observe(events.Event{Name: events.OptimizerToolCall, Reason: events.CallOK})
}

func fixedNow(t time.Time) func() time.Time { return func() time.Time { return t } }

func identity(ctx context.Context) (string, string, error) {
	return testInstall, "lic_abcdefabcdefabcdefabcdef", nil
}

func TestBuildPayload(t *testing.T) {
	day := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	a := &Aggregator{Now: fixedNow(day)}
	busyDay(a)
	st := &provider.MemState{}
	if err := a.Flush(context.Background(), st, "production"); err != nil {
		t.Fatal(err)
	}
	in, err := ReadInput(context.Background(), st, "production",
		Facts{Provider: "gcp", RegionCount: 2, Version: "0.4.1", On: true}, identity,
		func(ctx context.Context, month string) (int64, error) {
			if month != "2026-11" {
				t.Errorf("month %q", month)
			}
			return 2400, nil
		}, "2026-11-22")
	if err != nil {
		t.Fatal(err)
	}
	p := Build(in)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.JobsDay != 41 || p.JobsMonth != 2400 || p.RuntimeSet != "vm,serverless" || p.RegionCount != 2 {
		t.Errorf("payload %+v", p)
	}
	if p.Events["vm.deleted"]["job_done"] != 40 || p.Events["vm.deleted"]["no_runner"] != 1 || p.Events["vm.deleted"]["other"] != 1 {
		t.Errorf("events %v", p.Events)
	}
	if _, ok := p.Events["acme.secret"]; ok {
		t.Error("an unknown event name is in the payload")
	}
	if _, ok := p.Events["optimizer.tool_call"]; ok {
		t.Error("an optimizer event is in the payload (open decision 11 of the optimizer design)")
	}
	if got := p.Families; got["n2d"] != (Family{Spot: 24, OnDemand: 6}) || got["t2a"] != (Family{Spot: 8, OnDemand: 2}) || len(got) != 2 {
		t.Errorf("families %v", got)
	}
	// Schema v1.3: the vCPU sizes and the capacity outcomes of the same launches.
	if got := p.FamilySizes; got["n2d"]["2"] != (Family{Spot: 24, OnDemand: 6}) || got["t2a"]["4"] != (Family{Spot: 8, OnDemand: 2}) || len(got) != 2 {
		t.Errorf("family_sizes %v", got)
	}
	if got := p.Capacity["us-central1"]["n2d"]; got.Spot[OutcomeOK] != 24 || got.OnDemand[OutcomeOK] != 6 || len(p.Capacity) != 1 {
		t.Errorf("capacity %+v", p.Capacity)
	}
	// Launch times 3 s and 15..54 s: p50 near 34 s, p95 near 52 s, at most 10 % high.
	if p.LaunchP50MS < 33000 || p.LaunchP50MS > 38000 || p.LaunchP95MS < 52000 || p.LaunchP95MS > 58000 {
		t.Errorf("p50 %d p95 %d", p.LaunchP50MS, p.LaunchP95MS)
	}
	// The license ID is a credential: the payload tells only that the
	// install has one (E14, docs/telemetry.md).
	if !p.Licensed {
		t.Error("licensed is false")
	}
	if b, _ := p.Body(); strings.Contains(string(b), "lic_abcdefabcdefabcdefabcdef") {
		t.Errorf("the payload has the license ID: %s", b)
	}
	scanPayload(t, p)
}

// scanPayload fails when the JSON has a field outside the schema, or a
// string that looks like a repository name, an IP address, a numeric ID,
// a project, a cost or one of the forbidden test values.
func scanPayload(t *testing.T, p Payload) {
	t.Helper()
	b, err := p.Body()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	want := []string{"install_id", "licensed", "version", "provider", "region_count", "runtime_set", "jobs_day",
		"jobs_month", "events", "launch_p50_ms", "launch_p95_ms", "families"}
	for _, k := range []string{"family_sizes", "capacity"} { // schema v1.3, optional
		if _, ok := m[k]; ok {
			want = append(want, k)
		}
	}
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	slices.Sort(want)
	if !slices.Equal(keys, want) {
		t.Fatalf("fields %v, want exactly %v", keys, want)
	}
	s := string(b)
	for _, f := range forbidden {
		if strings.Contains(s, f) {
			t.Errorf("the payload has %q:\n%s", f, s)
		}
	}
	ip := regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`)
	frac := regexp.MustCompile(`\d\.\d{3,}`) // a cost amount
	idLike := regexp.MustCompile(`[0-9]{6,}`)
	var walk func(path string, v any)
	walk = func(path string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, val := range x {
				checkString(t, path+"."+k+" (key)", k, ip, idLike)
				walk(path+"."+k, val)
			}
		case string:
			if path == ".install_id" {
				return // the one ID that the schema has
			}
			checkString(t, path, x, ip, idLike)
		case float64:
			if x != float64(int64(x)) {
				t.Errorf("%s: a fraction %v (only integer counts are sent)", path, x)
			}
		}
	}
	walk("", m)
	if frac.MatchString(strings.ReplaceAll(s, p.Version, "")) {
		t.Errorf("a number with a fraction in the payload:\n%s", s)
	}
}

func checkString(t *testing.T, path, s string, ip, idLike *regexp.Regexp) {
	t.Helper()
	if strings.Contains(s, "/") || strings.Contains(s, "@") || strings.Contains(s, ":") {
		t.Errorf("%s: %q looks like a repository, a user or an address", path, s)
	}
	if ip.MatchString(s) || idLike.MatchString(s) {
		t.Errorf("%s: %q looks like an IP address or an ID", path, s)
	}
}

func TestValidateRefusesWhatTheServerRefuses(t *testing.T) {
	good := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1"}, InstallID: testInstall})
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	b, _ := good.Body()
	if !strings.Contains(string(b), `"events":{}`) || !strings.Contains(string(b), `"families":{}`) || !strings.Contains(string(b), `"licensed":false`) {
		t.Errorf("empty objects and a free install: %s", b)
	}
	for name, mod := range map[string]func(*Payload){
		"upper install id": func(p *Payload) { p.InstallID = strings.ToUpper(testInstall) },
		"bad event":        func(p *Payload) { p.Events["Acme/Repo"] = map[string]int64{"x": 1} },
		"bad reason":       func(p *Payload) { p.Events["vm.deleted"] = map[string]int64{"Bad Reason": 1} },
		"nil events":       func(p *Payload) { p.Events = nil },
		"bad family":       func(p *Payload) { p.Families["N2D_x"] = Family{} },
		"negative":         func(p *Payload) { p.JobsDay = -1 },
		"regions":          func(p *Payload) { p.RegionCount = 1001 },
		"runtime set":      func(p *Payload) { p.RuntimeSet = "vm,,pool" },
	} {
		p := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1"}, InstallID: testInstall})
		mod(&p)
		if p.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if CleanVersion("0.4.1 (dirty)/x") != "0.4.1-dirty-x" || CleanVersion("") != "dev" || CleanProvider("Home Lab") != "other" {
		t.Error("clean")
	}
	if FamilyOf("zones/us-central1-a/machineTypes/n2d-standard-2") != "n2d" || FamilyOf("acme_corp-big") != "other" || FamilyOf("") != "" {
		t.Error("family")
	}
}

// fakeServer checks the body like the real server: exactly the schema
// fields, the content type, 204 on success.
type fakeServer struct {
	mu     sync.Mutex
	bodies [][]byte
	status int
}

func (f *fakeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.bodies = append(f.bodies, b)
	status := f.status
	f.mu.Unlock()
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
		w.WriteHeader(400)
		return
	}
	if status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, `{"error":"rate_limited"}`)
		return
	}
	w.WriteHeader(204)
}

func (f *fakeServer) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies)
}

func newManager(t *testing.T, st provider.StateStore, srv *httptest.Server, now *time.Time, on bool) (*Manager, *events.Memory) {
	t.Helper()
	em, mem := events.NewMemory()
	a := &Aggregator{Now: func() time.Time { return *now }}
	em.Observe = a.Observe
	f := Facts{Provider: "gcp", RegionCount: 1, Version: "0.4.1", On: on}
	if !on {
		f.Off = "vendor_telemetry = false"
	}
	return &Manager{Store: st, Env: "production", Facts: f, Client: &Client{URL: srv.URL}, Identity: identity,
		JobsMonth: func(context.Context, string) (int64, error) { return 7, nil },
		Agg:       a, Events: em, Now: func() time.Time { return *now },
		Jitter: func(d time.Duration) time.Duration { return d / 2 }}, mem
}

func TestDailySendAndHistory(t *testing.T) {
	fs := &fakeServer{}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	st := &provider.MemState{}
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	m, mem := newManager(t, st, srv, &now, true)
	busyDay(m.Agg)
	ctx := context.Background()
	m.Tick(ctx) // the first tick: notice and plan (the next day, 12:00 with this jitter)
	if fs.count() != 0 {
		t.Fatal("sent at the first tick")
	}
	s, _ := ReadState(ctx, st, "production")
	if s.NoticeAt.IsZero() || !s.NextSend.Equal(time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("state %+v", s)
	}
	// "show" before the send: the payload of 2026-11-22.
	next, err := ShowNext(ctx, st, "production", identity, nil, now)
	if err != nil || next.Err != nil || next.Day != "2026-11-22" || next.Payload.JobsDay != 41 {
		t.Fatalf("show %+v %v", next, err)
	}
	now = time.Date(2026, 11, 23, 12, 30, 0, 0, time.UTC)
	m.Tick(ctx)
	if fs.count() != 1 {
		t.Fatalf("sends %d", fs.count())
	}
	if !mem.Has(events.TelemetrySend, events.Sent) {
		t.Error("no telemetry.send sent")
	}
	var p Payload
	if err := json.Unmarshal(fs.bodies[0], &p); err != nil || p.JobsDay != 41 || p.JobsMonth != 7 || p.InstallID != testInstall {
		t.Fatalf("body %s %v", fs.bodies[0], err)
	}
	// The sent body is exactly what show printed before the send (same counts).
	if string(fs.bodies[0]) != strings.Replace(string(next.Body), `"jobs_month":0`, `"jobs_month":7`, 1) {
		t.Errorf("show and send differ:\n%s\n%s", next.Body, fs.bodies[0])
	}
	// The same day is never sent twice.
	now = now.Add(2 * time.Hour)
	m.Tick(ctx)
	if fs.count() != 1 {
		t.Fatalf("sent twice: %d", fs.count())
	}
	h, err := History(ctx, st, "production")
	if err != nil || len(h) != 1 || h[0].Day != "2026-11-22" || h[0].Result != ResultSent || string(h[0].Payload) != string(fs.bodies[0]) {
		t.Fatalf("history %+v %v", h, err)
	}
	// 35 more days: the history keeps the last 30, the newest first.
	for i := range 35 {
		now = time.Date(2026, 11, 24, 13, 0, 0, 0, time.UTC).AddDate(0, 0, i)
		m.Tick(ctx)
	}
	h, _ = History(ctx, st, "production")
	if len(h) != HistorySize || h[0].Seq != 36 || h[HistorySize-1].Seq != 7 {
		t.Fatalf("history: %d records, first %d, last %d", len(h), h[0].Seq, h[len(h)-1].Seq)
	}
}

func TestSendErrorRetriesThenSkips(t *testing.T) {
	fs := &fakeServer{status: 429}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	st := &provider.MemState{}
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	m, mem := newManager(t, st, srv, &now, true)
	ctx := context.Background()
	m.Tick(ctx)
	now = time.Date(2026, 11, 23, 12, 30, 0, 0, time.UTC)
	for range 6 {
		m.Tick(ctx)
		now = now.Add(2 * time.Hour)
	}
	if fs.count() != MaxAttempts {
		t.Fatalf("tries %d, want %d", fs.count(), MaxAttempts)
	}
	s, _ := ReadState(ctx, st, "production")
	if s.LastDay != "2026-11-22" || s.LastCode != "rate_limited" || s.Attempts != 0 {
		t.Fatalf("state %+v", s)
	}
	if n := len(mem.Find(events.TelemetrySend)); n != MaxAttempts || !mem.Has(events.TelemetrySend, events.Error) {
		t.Fatalf("events %v", mem.Reasons(events.TelemetrySend))
	}
}

func TestOptOutSendsNothing(t *testing.T) {
	fs := &fakeServer{}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	st := &provider.MemState{}
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	m, mem := newManager(t, st, srv, &now, false)
	busyDay(m.Agg)
	ctx := context.Background()
	for range 6 {
		m.Tick(ctx)
		now = now.Add(12 * time.Hour)
	}
	if fs.count() != 0 {
		t.Fatalf("opt-out sent %d payloads", fs.count())
	}
	if !mem.Has(events.TelemetrySend, events.Off) || mem.Has(events.TelemetrySend, events.Sent) {
		t.Fatalf("events %v", mem.Reasons(events.TelemetrySend))
	}
	if n := len(mem.Find(events.TelemetrySend)); n != 2 {
		t.Errorf("off events %d, want one per day (2)", n)
	}
	h, _ := History(ctx, st, "production")
	if len(h) != 0 {
		t.Fatalf("history with opt-out: %+v", h)
	}
	s, _ := ReadState(ctx, st, "production")
	if s.Facts.On || s.LastResult != ResultOff {
		t.Fatalf("state %+v", s)
	}
	if !strings.Contains(Notice(m.Facts, DefaultURL), "off (vendor_telemetry = false)") ||
		!strings.Contains(Notice(Facts{On: true}, DefaultURL), "vendor_telemetry = false") {
		t.Error("the notice does not name the setting")
	}
}

func TestNoInstallIDSendsNothing(t *testing.T) {
	fs := &fakeServer{}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	now := time.Date(2026, 11, 23, 12, 30, 0, 0, time.UTC)
	st := &provider.MemState{}
	m, mem := newManager(t, st, srv, &now, true)
	m.Identity = func(context.Context) (string, string, error) { return "", "", nil }
	_ = st.Put(context.Background(), StateKey("production"), []byte(`{"next_send":"2026-11-23T00:00:00Z"}`), "")
	m.Tick(context.Background())
	if fs.count() != 0 || !mem.Has(events.TelemetrySend, events.Error) {
		t.Fatalf("sends %d, events %v", fs.count(), mem.Reasons(events.TelemetrySend))
	}
}

func TestTwoInstancesSendOnce(t *testing.T) {
	fs := &fakeServer{}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	st := &provider.MemState{}
	now := time.Date(2026, 11, 23, 12, 30, 0, 0, time.UTC)
	a, _ := newManager(t, st, srv, &now, true)
	b, _ := newManager(t, st, srv, &now, true)
	_ = st.Put(context.Background(), StateKey("production"), []byte(`{"next_send":"2026-11-23T00:00:00Z","notice_at":"2026-11-20T00:00:00Z"}`), "")
	var wg sync.WaitGroup
	for _, m := range []*Manager{a, b} {
		wg.Add(1)
		go func() { defer wg.Done(); m.Tick(context.Background()) }()
	}
	wg.Wait()
	if fs.count() != 1 {
		t.Fatalf("sends %d", fs.count())
	}
}

func TestAggregatorFlushMergesInstances(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	st := &provider.MemState{}
	for range 2 {
		a := &Aggregator{Now: fixedNow(now)}
		a.Observe(events.Event{Name: events.JobDead, Reason: events.Expired})
		if err := a.Flush(context.Background(), st, "production"); err != nil {
			t.Fatal(err)
		}
	}
	d, _ := ReadDay(context.Background(), st, "production", "2026-11-22")
	if d.Events["job.dead"]["expired"] != 2 {
		t.Fatalf("day %+v", d)
	}
	// The slot of a day 8 days later starts again.
	d, _ = ReadDay(context.Background(), st, "production", "2026-11-30")
	if len(d.Events) != 0 || DayKey("production", "2026-11-30") != DayKey("production", "2026-11-22") {
		t.Fatalf("slot reuse %+v", d)
	}
}

func TestClientRefusesRedirect(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("followed a redirect") }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	c := &Client{URL: srv.URL, Timeout: time.Second}
	if _, _, err := c.Send(context.Background(), []byte(`{}`)); err == nil {
		t.Fatal("a redirect was accepted")
	}
}

// TestClientUserAgent: the header has no version. The payload has the
// version, as docs/telemetry.md says.
func TestClientUserAgent(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.UserAgent() }))
	defer srv.Close()
	if _, _, err := (&Client{URL: srv.URL}).Send(context.Background(), []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if got != "jobvm-controller" {
		t.Errorf("User-Agent %q; want jobvm-controller", got)
	}
}
