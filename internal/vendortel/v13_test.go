// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/provider"
)

// capacityDay feeds the capacity events of one day, with names and IDs
// in all fields that an event can have.
func capacityDay(a *Aggregator) {
	base := events.Event{JobID: 123456789, RunID: 987654, Repo: "acme/secret-repo", Workflow: "deploy-prod",
		JobName: "build-linux", Runner: "jobvm-acme-123456789", VM: "jobvm-acme-123456789", Zone: "us-central1-a",
		Details: map[string]any{"project": "my-project-42", "ip": "10.1.2.3", "cost_usd": 0.0123, "user": "octocat"}}
	add := func(n int, name events.Name, r events.Reason, mt, spot, zone string, det map[string]any) {
		for range n {
			ev := base
			ev.Name, ev.Reason, ev.MachineType, ev.Spot, ev.Zone = name, r, mt, spot, zone
			if det != nil {
				ev.Details = det
			}
			a.Observe(ev)
		}
	}
	z := "us-central1-a"
	add(10, events.LaunchDone, events.RuntimeVM, "n2d-standard-4", "true", z, nil)
	add(3, events.LaunchDone, events.RuntimeVM, "n2d-standard-4", "false", z, nil)
	add(2, events.LaunchDone, events.RuntimePool, "zones/us-central1-b/machineTypes/n2d-standard-8", "true", "us-central1-b", nil)
	add(1, events.LaunchDone, events.RuntimeVM, "e2-medium", "false", z, nil)
	add(1, events.LaunchDone, events.RuntimeVM, "a3-highgpu-8g", "false", z, nil)
	add(1, events.LaunchDone, events.RuntimeVM, "n2d-custom-6-12288", "true", "europe-west4-a", nil)
	add(4, events.LaunchFail, events.NoCapacity, "n2d-standard-4", "true", z, nil)
	add(2, events.LaunchFail, events.Quota, "n2d-standard-4", "false", z, nil)
	add(1, events.LaunchFail, events.NotOffered, "n2d-standard-4", "true", z, nil)
	add(5, events.LaunchFail, events.Error, "n2d-standard-4", "true", z, nil) // not a capacity outcome
	// The fallback VM is on-demand; the first choice was spot.
	add(2, events.LaunchFallback, events.OnDemand, "n2d-standard-4", "false", z, map[string]any{"first_spot": true, "first_zone": z})
	add(1, events.LaunchFallback, events.OtherZone, "n2d-standard-4", "true", "us-central1-c", map[string]any{"first_spot": true})
	add(1, events.LaunchFallback, events.OtherRegion, "n2d-standard-4", "true", "europe-west4-a", map[string]any{"first_spot": true})
	add(2, events.VMPreempted, events.Rerun, "n2d-standard-4", "true", z, nil)
	add(1, events.JobRelaunch, events.Preempted, "n2d-standard-4", "true", z, nil)
	add(1, events.JobRelaunch, events.Preempted, "", "", z, nil) // no machine type: no count
	add(1, events.JobRelaunch, events.QueuedAgain, "n2d-standard-4", "true", z, nil)
	// A home lab zone is not a public GCP region: "other".
	add(1, events.LaunchDone, events.RuntimeVM, "n2d-standard-2", "false", "acme-rack1-a", nil)
	// No zone: the region of the details, when it is a known region.
	add(1, events.LaunchFail, events.NoCapacity, "c4a-standard-2", "true", "", map[string]any{"region": "asia-east1"})
	// A serverless launch is not a VM launch.
	add(3, events.LaunchDone, events.RuntimeServerless, "", "", "", nil)
}

func TestV13SizesAndCapacity(t *testing.T) {
	day := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	a := &Aggregator{Now: fixedNow(day)}
	capacityDay(a)
	p := Build(v12Input(t, a, Facts{Provider: "gcp", Version: "0.4.1", On: true}))
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.Schema() != "1.3" {
		t.Errorf("schema %s", p.Schema())
	}
	wantSizes := map[string]map[string]Family{
		"n2d": {"4": {Spot: 10, OnDemand: 3}, "8": {Spot: 2}, "6": {Spot: 1}, "2": {OnDemand: 1}},
		"e2":  {"shared": {OnDemand: 1}},
		"a3":  {"other": {OnDemand: 1}},
	}
	if fmt.Sprint(p.FamilySizes) != fmt.Sprint(wantSizes) {
		t.Errorf("family_sizes\n got %v\nwant %v", p.FamilySizes, wantSizes)
	}
	// The existing field families stays the same.
	if p.Families["n2d"] != (Family{Spot: 13, OnDemand: 4}) {
		t.Errorf("families %v", p.Families)
	}
	uc := p.Capacity["us-central1"]["n2d"]
	wantSpot := map[string]int64{OutcomeOK: 12, OutcomeNoCapacity: 4, OutcomeNotOffered: 1, OutcomeFallbackOnDemand: 2,
		OutcomeFallbackOtherZone: 1, OutcomePreempted: 3}
	wantOD := map[string]int64{OutcomeOK: 3, OutcomeQuota: 2}
	if fmt.Sprint(uc.Spot) != fmt.Sprint(wantSpot) || fmt.Sprint(uc.OnDemand) != fmt.Sprint(wantOD) {
		t.Errorf("capacity us-central1 n2d %+v", uc)
	}
	ew := p.Capacity["europe-west4"]["n2d"]
	if ew.Spot[OutcomeOK] != 1 || ew.Spot[OutcomeFallbackOtherRegion] != 1 || len(ew.OnDemand) != 0 {
		t.Errorf("capacity europe-west4 %+v", ew)
	}
	if p.Capacity["other"]["n2d"].OnDemand[OutcomeOK] != 1 {
		t.Errorf("a home lab zone: %+v", p.Capacity["other"])
	}
	if p.Capacity["asia-east1"]["c4a"].Spot[OutcomeNoCapacity] != 1 {
		t.Errorf("the region of the details: %+v", p.Capacity["asia-east1"])
	}
	if p.Capacity["us-central1"]["e2"].OnDemand[OutcomeOK] != 1 || p.Capacity["us-central1"]["a3"].OnDemand[OutcomeOK] != 1 {
		t.Errorf("capacity e2, a3 %+v", p.Capacity["us-central1"])
	}
	b, _ := p.Body()
	if strings.Contains(fmt.Sprint(p.Capacity), "error") {
		t.Errorf("launch.fail error is a capacity outcome: %v", p.Capacity)
	}
	for _, s := range []string{"us-central1-a", "us-central1-b", "europe-west4-a", "acme-rack1"} {
		if strings.Contains(string(b), s) {
			t.Errorf("the payload has %q:\n%s", s, b)
		}
	}
	scanPayload(t, p)
	// The v1.2 and v1.1 forms have no v1.3 field.
	for _, q := range []Payload{p.V12(), p.V11()} {
		if q.HasV13() {
			t.Errorf("v1.3 fields in %s", q.Schema())
		}
		if bb, err := q.Body(); err != nil || strings.Contains(string(bb), `"family_sizes"`) || strings.Contains(string(bb), `"capacity"`) {
			t.Errorf("older form %s %v", bb, err)
		}
	}
}

func TestSizeAndRegionKeys(t *testing.T) {
	for mt, want := range map[string]string{
		"n2d-standard-4": "4", "c4-standard-8-lssd": "8", "n2d-custom-6-12288": "6", "custom-2-4096": "2",
		"e2-micro": "shared", "g1-small": "shared", "a3-highgpu-8g": "other", "t2a": "other",
		"projects/p/zones/us-central1-a/machineTypes/c4a-highcpu-16": "16", "n2-standard-99999": "other", "": "",
	} {
		if got := SizeOf(mt); got != want {
			t.Errorf("SizeOf(%q) = %q, want %q", mt, got, want)
		}
	}
	for zone, want := range map[string]string{
		"us-central1-a": "us-central1", "europe-west10-b": "europe-west10", "acme-rack1-a": "other",
		"us-central99-a": "other", "": "other", "lab": "other",
	} {
		if got := RegionKeyOf(zone); got != want {
			t.Errorf("RegionKeyOf(%q) = %q, want %q", zone, got, want)
		}
	}
}

func TestV13Caps(t *testing.T) {
	d := Day{Day: "2026-11-22", Sizes: map[string]map[string]Family{}, Capacity: map[string]map[string]CapacityModes{}}
	// 100 size cells: the 64 with the most launches stay.
	for i := 1; i <= 100; i++ {
		f := fmt.Sprintf("f%d", i%10)
		if d.Sizes[f] == nil {
			d.Sizes[f] = map[string]Family{}
		}
		d.Sizes[f][fmt.Sprint(i)] = Family{Spot: int64(i)}
	}
	// 40 capacity cells: the 32 with the largest sum stay. Unknown
	// outcomes, bad sizes and bad regions never count.
	regions := []string{"us-central1", "us-east1", "europe-west4", "asia-east1"}
	for i := 1; i <= 40; i++ {
		r := regions[i%4]
		if d.Capacity[r] == nil {
			d.Capacity[r] = map[string]CapacityModes{}
		}
		d.Capacity[r][fmt.Sprintf("f%d", i)] = CapacityModes{Spot: map[string]int64{OutcomeOK: int64(i), "acme_secret": 5}}
	}
	d.Sizes["n2d"] = map[string]Family{"acme": {Spot: 1000}}
	d.Capacity["us-central1-a"] = map[string]CapacityModes{"n2d": {Spot: map[string]int64{OutcomeOK: 1000}}}
	d.Capacity["us-central1"]["Bad Family"] = CapacityModes{Spot: map[string]int64{OutcomeOK: 1000}}
	d.Capacity["us-central1"]["empty"] = CapacityModes{Spot: map[string]int64{"acme_secret": 9}}
	p := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1"}, InstallID: testInstall, Day: d})
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	var cells int
	for f, sz := range p.FamilySizes {
		for s, c := range sz {
			cells++
			if c.Spot < 37 || f == "n2d" {
				t.Errorf("a small or bad size cell stays: %s %s %v", f, s, c)
			}
		}
	}
	if cells != MaxSizeCells {
		t.Errorf("size cells %d, want %d", cells, MaxSizeCells)
	}
	cells = 0
	for r, fams := range p.Capacity {
		for f, m := range fams {
			cells++
			if len(m.Spot) != 1 || m.Spot[OutcomeOK] < 9 || r == "us-central1-a" || f == "Bad Family" || f == "empty" {
				t.Errorf("a small or bad capacity cell stays: %s %s %+v", r, f, m)
			}
		}
	}
	if cells != MaxCapacityCells {
		t.Errorf("capacity cells %d, want %d", cells, MaxCapacityCells)
	}
}

func TestV13ValidateRefusesWhatTheServerMustRefuse(t *testing.T) {
	good := func() Payload {
		p := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1"}, InstallID: testInstall})
		p.FamilySizes = map[string]map[string]Family{"n2d": {"4": {Spot: 1}}}
		p.Capacity = map[string]map[string]CapacityModes{"us-central1": {"n2d": {Spot: map[string]int64{OutcomeOK: 1}}}}
		return p
	}
	if err := good().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Payload){
		"size key":       func(p *Payload) { p.FamilySizes["n2d"]["0"] = Family{} },
		"size word":      func(p *Payload) { p.FamilySizes["n2d"]["big"] = Family{} },
		"sizes family":   func(p *Payload) { p.FamilySizes["N2D"] = map[string]Family{"4": {}} },
		"no size":        func(p *Payload) { p.FamilySizes["c4"] = map[string]Family{} },
		"negative size":  func(p *Payload) { p.FamilySizes["n2d"]["4"] = Family{Spot: -1} },
		"zone as region": func(p *Payload) { p.Capacity["us-central1-a"] = p.Capacity["us-central1"] },
		"capacity family": func(p *Payload) {
			p.Capacity["us-central1"]["N2D"] = CapacityModes{Spot: map[string]int64{OutcomeOK: 1}}
		},
		"outcome": func(p *Payload) {
			p.Capacity["us-central1"]["n2d"] = CapacityModes{Spot: map[string]int64{"stockout": 1}}
		},
		"no outcome": func(p *Payload) { p.Capacity["us-central1"]["c4"] = CapacityModes{} },
		"no family":  func(p *Payload) { p.Capacity["us-east1"] = map[string]CapacityModes{} },
		"count":      func(p *Payload) { p.Capacity["us-central1"]["n2d"].Spot[OutcomeOK] = MaxCount + 1 },
		"size cells": func(p *Payload) {
			for i := 1; i <= MaxSizeCells; i++ {
				p.FamilySizes["n2d"][fmt.Sprint(i+10)] = Family{Spot: 1}
			}
		},
		"capacity cells": func(p *Payload) {
			for i := 0; i <= MaxCapacityCells; i++ {
				p.Capacity["us-central1"][fmt.Sprintf("f%d", i)] = CapacityModes{Spot: map[string]int64{OutcomeOK: 1}}
			}
		},
	} {
		p := good()
		mod(&p)
		if p.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// refuseServer refuses a body that has one of the words, as an older
// server that does not know a field.
type refuseServer struct {
	mu     sync.Mutex
	words  []string
	bodies []string
}

func (s *refuseServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.mu.Lock()
	s.bodies = append(s.bodies, string(b))
	s.mu.Unlock()
	for _, x := range s.words {
		if strings.Contains(string(b), x) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"bad_request"}`)
			return
		}
	}
	w.WriteHeader(204)
}

func TestV13FallbackToOlderSchema(t *testing.T) {
	for _, tc := range []struct {
		name  string
		words []string
		sends int
	}{
		{"server 0.3 (v1.2)", []string{`"family_sizes"`, `"capacity"`}, 2},
		{"server 0.2 (v1.1)", []string{`"family_sizes"`, `"capacity"`, `"uptime_s"`}, 3},
		{"server with v1.3", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := &refuseServer{words: tc.words}
			srv := httptest.NewServer(fs)
			defer srv.Close()
			st := &provider.MemState{}
			now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
			m, mem := newManager(t, st, srv, &now, true)
			m.Started = now.Add(-time.Hour)
			capacityDay(m.Agg)
			ctx := context.Background()
			m.Tick(ctx)
			now = time.Date(2026, 11, 23, 13, 0, 0, 0, time.UTC)
			m.Tick(ctx)
			if len(fs.bodies) != tc.sends {
				t.Fatalf("sends %d, want %d: %q", len(fs.bodies), tc.sends, fs.bodies)
			}
			if !strings.Contains(fs.bodies[0], `"family_sizes"`) || !strings.Contains(fs.bodies[0], `"capacity"`) {
				t.Errorf("the first body has no v1.3 field: %s", fs.bodies[0])
			}
			last := fs.bodies[len(fs.bodies)-1]
			if tc.words != nil && (strings.Contains(last, `"family_sizes"`) || strings.Contains(last, `"capacity"`)) {
				t.Errorf("the last body has a v1.3 field: %s", last)
			}
			if !mem.Has(events.TelemetrySend, events.Sent) {
				t.Error("no telemetry.send sent")
			}
			h, _ := History(ctx, st, "production")
			if len(h) != 1 || string(h[0].Payload) != last {
				t.Errorf("history %+v", h)
			}
		})
	}
}

func TestV13OptOutSendsNothing(t *testing.T) {
	fs := &refuseServer{}
	srv := httptest.NewServer(fs)
	defer srv.Close()
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	m, _ := newManager(t, &provider.MemState{}, srv, &now, false)
	capacityDay(m.Agg)
	ctx := context.Background()
	for range 4 {
		m.Tick(ctx)
		now = now.Add(12 * time.Hour)
	}
	if len(fs.bodies) != 0 {
		t.Fatalf("opt-out sent %d payloads", len(fs.bodies))
	}
}
