// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/jobend"
	"github.com/jobvm/cli/provider"
)

// v12Day feeds job.timeline, sticky.op events and cache totals with
// names and IDs in all fields that an event can have.
func v12Day(a *Aggregator) {
	for i := range 20 {
		a.Observe(events.Event{Name: events.JobTimeline, Reason: events.Complete, JobID: 123456789 + int64(i),
			Repo: "acme/secret-repo", VM: "jobvm-acme-123456789", Zone: "us-central1-a",
			Details: map[string]any{
				jobend.DetailPhases: map[string]int64{
					jobend.PhaseVMInsert: int64(10000 + i*100), jobend.PhaseGuestBoot: 4000, jobend.PhaseGitHubAssign: 0,
					"acme_secret_phase": 5,
				},
				"conclusion": "success", "project": "my-project-42",
			}})
	}
	// A timeline from the event log form (JSON numbers are float64).
	a.Observe(events.Event{Name: events.JobTimeline, Reason: events.Partial,
		Details: map[string]any{jobend.DetailPhases: map[string]any{jobend.PhaseVMInsert: float64(30000)}}})
	for _, r := range []events.Reason{events.RestoreImage, events.RestoreSnapshot, events.RestoreEmpty, events.RestoreFallback, events.Save} {
		a.Observe(events.Event{Name: events.StickyOp, Reason: r, Repo: "acme/secret-repo"})
	}
	a.CacheUse("actions", 1, 1, 5000, 0)
	a.CacheUse("actions", 1, 0, 0, 0)
	a.CacheUse("actions", 0, 0, 0, 7000)
	a.CacheUse("bazel", 0, 0, 0, 300)
	a.CacheUse("acme-secret", 1, 1, 1, 1) // not a cache type: never counts
}

func v12Input(t *testing.T, a *Aggregator, f Facts) Input {
	t.Helper()
	st := &provider.MemState{}
	if err := a.Flush(context.Background(), st, "production"); err != nil {
		t.Fatal(err)
	}
	in, err := ReadInput(context.Background(), st, "production", f, identity, nil, DayOf(a.now()))
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestV12TimelineAndCache(t *testing.T) {
	a := &Aggregator{Now: fixedNow(time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC))}
	v12Day(a)
	a.DoctorResults(map[string]string{"gcp.images": "WARN", "gcp.firewall": "PASS", "Bad ID/acme": "FAIL", "gcp.tasks": "unknown"})
	in := v12Input(t, a, Facts{Provider: "gcp", Version: "0.4.1", On: true})
	in.UptimeS = 7200
	p := Build(in)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	// vm_insert: 10.0 to 11.9 s and one 30 s; p50 near 11 s, at most 10 % high.
	if v := p.TimelineP50MS[jobend.PhaseVMInsert]; v < 10900 || v > 12100 {
		t.Errorf("vm_insert p50 %d", v)
	}
	if v := p.TimelineP95MS[jobend.PhaseVMInsert]; v < 11900 || v > 13100 {
		t.Errorf("vm_insert p95 %d", v)
	}
	if p.TimelineP50MS[jobend.PhaseGitHubAssign] != 0 || p.TimelineP50MS[jobend.PhaseGuestBoot] < 4000 || p.TimelineP50MS[jobend.PhaseGuestBoot] > 4400 {
		t.Errorf("timeline %v", p.TimelineP50MS)
	}
	if _, ok := p.TimelineP50MS[jobend.PhaseGitHubAssign]; !ok || len(p.TimelineP50MS) != 3 || len(p.TimelineP95MS) != 3 {
		t.Errorf("phases %v %v", p.TimelineP50MS, p.TimelineP95MS)
	}
	want := map[string]CacheTotals{
		"actions": {Lookups: 2, Hits: 1, BytesRestored: 5000, BytesSaved: 7000},
		"bazel":   {BytesSaved: 300},
		"sticky":  {Lookups: 4, Hits: 2},
	}
	if len(p.Cache) != len(want) {
		t.Errorf("cache %v", p.Cache)
	}
	for k, w := range want {
		if p.Cache[k] != w {
			t.Errorf("cache %s = %+v, want %+v", k, p.Cache[k], w)
		}
	}
	if len(p.Doctor) != 2 || p.Doctor["gcp.images"]["warn"] != 1 || p.Doctor["gcp.firewall"]["pass"] != 1 {
		t.Errorf("doctor %v", p.Doctor)
	}
	if p.UptimeS != 7200 || p.CrashReports || p.Crashes != nil {
		t.Errorf("uptime %d crash %v %v", p.UptimeS, p.CrashReports, p.Crashes)
	}
	b, _ := p.Body()
	for _, f := range forbidden {
		if strings.Contains(string(b), f) {
			t.Errorf("the payload has %q:\n%s", f, b)
		}
	}
	// Exactly the fields of the schema, also inside the v1.2 objects.
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	for _, k := range []string{"timeline_p50_ms", "timeline_p95_ms", "cache", "doctor", "uptime_s"} {
		if _, ok := m[k]; !ok {
			t.Errorf("no %s in %s", k, b)
		}
	}
	// The v1.1 form has none of them.
	b11, err := p.V11().Body()
	if err != nil || strings.Contains(string(b11), "timeline_p50_ms") || strings.Contains(string(b11), `"cache"`) || p.V11().HasV12() {
		t.Errorf("v1.1 body %s %v", b11, err)
	}
	if !p.HasV12() {
		t.Error("HasV12 false")
	}
}

func TestV12ValidateRefusesWhatTheServerRefuses(t *testing.T) {
	base := func() Payload {
		p := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1"}, InstallID: testInstall})
		p.TimelineP50MS = map[string]int64{"job": 1}
		p.TimelineP95MS = map[string]int64{"job": 2}
		p.Cache = map[string]CacheTotals{"actions": {Lookups: 2, Hits: 1}}
		p.Doctor = map[string]map[string]int64{"gcp.images": {"pass": 1}}
		return p
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	frames := []string{"main.main controller/cmd/controller/main.go:10"}
	for name, mod := range map[string]func(*Payload){
		"unknown phase":          func(p *Payload) { p.TimelineP50MS["boot"] = 1; p.TimelineP95MS["boot"] = 1 },
		"p95 other keys":         func(p *Payload) { p.TimelineP95MS = map[string]int64{"vm_insert": 1} },
		"p95 without p50":        func(p *Payload) { p.TimelineP50MS = nil },
		"unknown cache type":     func(p *Payload) { p.Cache["npm"] = CacheTotals{} },
		"hits over lookups":      func(p *Payload) { p.Cache["git"] = CacheTotals{Lookups: 1, Hits: 2} },
		"bad check ID":           func(p *Payload) { p.Doctor["GCP/x"] = map[string]int64{"pass": 1} },
		"bad status":             func(p *Payload) { p.Doctor["gcp.x"] = map[string]int64{"ok": 1} },
		"no status":              func(p *Payload) { p.Doctor["gcp.x"] = map[string]int64{} },
		"doctor count":           func(p *Payload) { p.Doctor["gcp.x"] = map[string]int64{"fail": 1001} },
		"crashes without opt-in": func(p *Payload) { p.Crashes = []Crash{{Count: 1, Frames: frames}} },
		"crash count 0":          func(p *Payload) { p.CrashReports = true; p.Crashes = []Crash{{Count: 0, Frames: frames}} },
		"crash frame value": func(p *Payload) {
			p.CrashReports = true
			p.Crashes = []Crash{{Count: 1, Frames: []string{`main.f("x") a.go:1`}}}
		},
		"4 crashes": func(p *Payload) {
			p.CrashReports = true
			p.Crashes = slices.Repeat([]Crash{{Count: 1, Frames: frames}}, 4)
		},
		"uptime": func(p *Payload) { p.UptimeS = MaxUptimeS + 1 },
	} {
		p := base()
		mod(&p)
		if p.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// boom panics with a message that must never be in a payload.
func boom(m map[string]int) int { return m["x"] / len(m) }

func TestCrashReports(t *testing.T) {
	a := &Aggregator{Now: fixedNow(time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC))}
	// Off: nothing is kept.
	func() {
		defer func() { ReportPanic(recover()) }()
		panic("secret-token-value")
	}()
	EnableCrashReports(a)
	defer EnableCrashReports(nil)
	for range 2 {
		func() {
			defer func() { ReportPanic(recover()) }()
			boom(nil) // integer divide by zero, a runtime error
		}()
	}
	func() {
		defer func() { ReportPanic(recover()) }()
		panic("secret-token-value 10.1.2.3")
	}()
	ReportPanic(nil) // no panic: nothing
	in := v12Input(t, a, Facts{Provider: "gcp", Version: "0.4.1", On: true, CrashReports: true})
	p := Build(in)
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if !p.CrashReports || len(p.Crashes) != 2 || p.Crashes[0].Count != 2 || p.Crashes[1].Count != 1 {
		t.Fatalf("crashes %+v", p.Crashes)
	}
	top := p.Crashes[0].Frames[0]
	// The file part is "controller/..." in the source repository and in
	// the CLI mirror (scripts/cli-release.sh): the same form in both trees.
	fn := reflect.TypeFor[Aggregator]().PkgPath() + ".boom "
	file := "controller/internal/vendortel/v12_test.go:"
	if !strings.HasPrefix(top, fn+file) {
		t.Errorf("top frame %q", top)
	}
	for _, c := range p.Crashes {
		for _, f := range c.Frames {
			if strings.HasPrefix(f, "runtime.") || strings.Contains(f, "ReportPanic") || strings.HasPrefix(f, "/") {
				t.Errorf("frame %q", f)
			}
		}
	}
	b, _ := p.Body()
	for _, s := range []string{"secret-token-value", "10.1.2.3", "divide", "/home/", "/srv/"} {
		if strings.Contains(string(b), s) {
			t.Errorf("the payload has %q:\n%s", s, b)
		}
	}
	// Without the opt-in in the facts the payload has no crash field.
	q := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1"}, InstallID: testInstall, Day: in.Day})
	if q.CrashReports || q.Crashes != nil {
		t.Errorf("no opt-in: %+v", q.Crashes)
	}
}

func TestCleanFile(t *testing.T) {
	for in, want := range map[string]string{
		"/home/someone/src/jobvm/controller/internal/server/jobend.go":      "controller/internal/server/jobend.go",
		"/build/controller/cmd/controller/main.go":                          "controller/cmd/controller/main.go",
		"/home/someone/go/pkg/mod/golang.org/x/net@v0.30.0/http2/server.go": "golang.org/x/net@v0.30.0/http2/server.go",
		"/usr/local/go/src/net/http/server.go":                              "net/http/server.go",
		"/opt/other/thing.go":                                               "other/thing.go",
		`C:\work\jobvm\controller\main.go`:                                  "controller/main.go",
	} {
		if got := cleanFile(in); got != want {
			t.Errorf("cleanFile(%q) = %q, want %q", in, got, want)
		}
	}
	// A file of this module: the same form for each root, so the source
	// repository and the jobvm/cli mirror (another module path and
	// folder) give the same frame.
	mod := strings.TrimSuffix(reflect.TypeFor[Aggregator]().PkgPath(), "/internal/vendortel")
	if len(moduleRoots) == 0 || moduleRoots[0] != mod {
		t.Fatalf("moduleRoots %q, want the module path %s first", moduleRoots, mod)
	}
	for _, r := range append(moduleRoots, `C:\build\cli`) {
		in := r + "/internal/vendortel/crash.go"
		want := "controller/internal/vendortel/crash.go"
		if r == `C:\build\cli` {
			// Not a root: the last two parts.
			want = "vendortel/crash.go"
		}
		if got := cleanFile(in); got != want {
			t.Errorf("cleanFile(%q) = %q, want %q", in, got, want)
		}
	}
	// A -trimpath build: the module path. The export to jobvm/cli rewrites
	// this path to the module path of the mirror.
	if got := cleanFile("github.com/jobvm/cli/cmd/jobvm/main.go"); got != "controller/cmd/jobvm/main.go" {
		t.Errorf("trimpath: %q", got)
	}
}

func TestFitDropsCrashesLast(t *testing.T) {
	p := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1"}, InstallID: testInstall})
	p.CrashReports = true
	long := "example.com/" + strings.Repeat("a", 180) + ".F " + strings.Repeat("b", 180) + ".go:1"
	for i := range MaxCrashes {
		p.Crashes = append(p.Crashes, Crash{Count: int64(10 - i), Frames: slices.Repeat([]string{long}, MaxFrames)})
	}
	p.Doctor = map[string]map[string]int64{}
	for i := range MaxDoctorChecks {
		p.Doctor["gcp.check-"+strings.Repeat("x", 30)+string(rune('a'+i%26))+string(rune('a'+i/26))] = map[string]int64{"pass": 1, "warn": 1, "fail": 1, "skip": 1}
	}
	if bodySize(p) <= MaxBodyBytes {
		t.Fatalf("the test payload fits already: %d", bodySize(p))
	}
	f := p.Fit()
	if err := f.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(f.Crashes) == 0 || len(f.Crashes) == MaxCrashes || f.Crashes[0].Count != 10 || len(f.Doctor) != MaxDoctorChecks {
		t.Errorf("fit: %d crashes, first count %d, %d doctor checks", len(f.Crashes), f.Crashes[0].Count, len(f.Doctor))
	}
}

func TestPanicHandlerReportsAndPanicsAgain(t *testing.T) {
	a := &Aggregator{Now: fixedNow(time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC))}
	EnableCrashReports(a)
	defer EnableCrashReports(nil)
	h := PanicHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { boom(nil) }))
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic did not go on")
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	abort := PanicHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	func() {
		defer func() { _ = recover() }()
		abort.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	d := a.pending[DayOf(a.now())]
	if d == nil || len(d.Crashes) != 1 || d.Crashes[0].Count != 1 {
		t.Fatalf("crashes %+v", d)
	}
}

// v11Server refuses a body with a v1.2 field, as a server older than 0.3.0.
type v11Server struct {
	mu     sync.Mutex
	bodies []string
}

func (s *v11Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.bodies = append(s.bodies, string(b))
	s.mu.Unlock()
	if strings.Contains(string(b), "timeline_p50_ms") || strings.Contains(string(b), "doctor") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		io.WriteString(w, `{"error":"bad_request"}`)
		return
	}
	w.WriteHeader(204)
}

func TestDoctorOncePerDayAndV11Fallback(t *testing.T) {
	fs := &v11Server{}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	st := &provider.MemState{}
	now := time.Date(2026, 11, 22, 0, 5, 0, 0, time.UTC)
	m, mem := newManager(t, st, srv, &now, true)
	var runs int
	m.Doctor = func(context.Context) map[string]string {
		runs++
		return map[string]string{"gcp.images": "PASS", "gcp.firewall": "FAIL"}
	}
	m.Started = now.Add(-time.Hour)
	v12Day(m.Agg)
	ctx := context.Background()
	m.Tick(ctx)
	now = now.Add(3 * time.Hour)
	m.Tick(ctx)
	if runs != 1 {
		t.Fatalf("doctor runs on one day: %d", runs)
	}
	// A second instance with the same store does not run it again.
	m2, _ := newManager(t, st, srv, &now, true)
	m2.Doctor = m.Doctor
	m2.Tick(ctx)
	if runs != 1 {
		t.Fatalf("doctor runs with two instances: %d", runs)
	}
	d, _ := ReadDay(ctx, st, "production", "2026-11-22")
	if d.Doctor["gcp.firewall"]["fail"] != 1 || d.Doctor["gcp.images"]["pass"] != 1 {
		t.Fatalf("stored doctor %v", d.Doctor)
	}
	// The send of the next day: the v1.2 body is refused, the v1.1 body is sent.
	now = time.Date(2026, 11, 23, 13, 0, 0, 0, time.UTC)
	m.Tick(ctx)
	if runs != 2 {
		t.Errorf("doctor runs on the second day: %d", runs)
	}
	if len(fs.bodies) != 2 || !strings.Contains(fs.bodies[0], `"uptime_s":`) || strings.Contains(fs.bodies[1], "timeline_p50_ms") || strings.Contains(fs.bodies[1], "uptime_s") {
		t.Fatalf("bodies %q", fs.bodies)
	}
	if !mem.Has(events.TelemetrySend, events.Sent) {
		t.Error("no telemetry.send sent")
	}
	h, _ := History(ctx, st, "production")
	if len(h) != 1 || string(h[0].Payload) != fs.bodies[1] {
		t.Errorf("history %+v", h)
	}
	// Off: no doctor run.
	off, _ := newManager(t, &provider.MemState{}, srv, &now, false)
	off.Doctor = m.Doctor
	off.Tick(ctx)
	if runs != 2 {
		t.Errorf("doctor ran with telemetry off")
	}
}
