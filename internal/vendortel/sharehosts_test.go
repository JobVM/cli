// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

func TestShareHostsOptIn(t *testing.T) {
	hosts := map[string]Traffic{"artifacts.acme.example": {Bytes: 52_000_000, Connections: 31}, "Bad Host!": {Bytes: 9}}
	off := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1"}, InstallID: testInstall, EgressHosts: hosts})
	b, err := off.Body()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "share_hosts") || strings.Contains(string(b), "egress_hosts") || strings.Contains(string(b), "acme") {
		t.Errorf("default (off) has host fields: %s", b)
	}
	on := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1", ShareHosts: true}, InstallID: testInstall, EgressHosts: hosts})
	b, err = on.Body()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"share_hosts":true,"egress_hosts":{"artifacts.acme.example":{"bytes":52000000,"connections":31}}`) {
		t.Errorf("opt-in body: %s", b)
	}
	// The opt-in with no host source: share_hosts alone (the server accepts it).
	alone := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1", ShareHosts: true}, InstallID: testInstall})
	b, _ = alone.Body()
	if !strings.HasSuffix(string(b), `"families":{},"share_hosts":true}`) {
		t.Errorf("share_hosts alone: %s", b)
	}
	bad := alone
	bad.ShareHosts, bad.EgressHosts = false, map[string]Traffic{"a.example": {Bytes: 1}}
	if bad.Validate() == nil {
		t.Error("egress_hosts without share_hosts: accepted")
	}
}

// TestFitDropsSmallestHosts: 200 hosts of 60 characters do not fit in 16
// KiB (jobvm-licensing docs/api.md: 40 characters with all v1.1 fields
// give 17345 bytes). Fit drops the hosts
// with the smallest bytes.
func TestFitDropsSmallestHosts(t *testing.T) {
	hosts := map[string]Traffic{}
	for i := range 300 {
		h := fmt.Sprintf("host-%03d.%s.example", i, strings.Repeat("x", 43)) // 60 characters
		hosts[h] = Traffic{Bytes: int64(1_000_000 + i), Connections: 3}
	}
	day := busyDayValue()
	p := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1", ShareHosts: true}, InstallID: testInstall, EgressHosts: hosts, Day: day})
	b, err := p.Body()
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > MaxBodyBytes {
		t.Fatalf("body %d bytes", len(b))
	}
	if n := len(p.EgressHosts); n == 0 || n >= MaxEgressHosts {
		t.Fatalf("kept %d hosts; want some dropped", n)
	}
	// The kept hosts are the largest.
	var minKept int64 = 1 << 62
	for _, tr := range p.EgressHosts {
		minKept = min(minKept, tr.Bytes)
	}
	for h, tr := range hosts {
		if _, ok := p.EgressHosts[h]; !ok && tr.Bytes > minKept {
			t.Errorf("dropped %s (%d bytes) but kept %d bytes", h, tr.Bytes, minKept)
		}
	}
	// One more host would not fit.
	var q Payload
	_ = json.Unmarshal(b, &q)
	if len(p.EgressHosts) < MaxEgressHosts {
		q.EgressHosts[strings.Repeat("y", 30)+".example"] = Traffic{Bytes: 1, Connections: 1}
		if nb, _ := json.Marshal(q); len(nb) <= MaxBodyBytes-60 {
			t.Errorf("Fit dropped too much: %d bytes with one more host", len(nb))
		}
	}
	// Few short hosts: all stay.
	small := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1", ShareHosts: true}, InstallID: testInstall,
		EgressHosts: map[string]Traffic{"a.example": {Bytes: 1}, "b.example": {Bytes: 2}}})
	if len(small.EgressHosts) != 2 {
		t.Errorf("small: %v", small.EgressHosts)
	}
}

// busyDayValue is a day with failure classes and other events.
func busyDayValue() Day {
	a := &Aggregator{Now: func() time.Time { return time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC) }}
	for range 5 {
		a.Observe(events.Event{Name: events.JobFailure, Reason: events.OOMKill})
		a.Observe(events.Event{Name: events.JobTimeline, Reason: events.Complete})
		a.Observe(events.Event{Name: events.RunnerStarted, Reason: events.RuntimeVM})
	}
	for _, d := range a.take() {
		return *d
	}
	return Day{}
}

// TestFailureClassesInPayload: the failure classes go into the payload
// as counts of the event job.failure (schema v1: the events field).
func TestFailureClassesInPayload(t *testing.T) {
	p := Build(Input{Facts: Facts{Provider: "gcp", Version: "0.4.1"}, InstallID: testInstall, Day: busyDayValue()})
	if p.Events["job.failure"]["oom_kill"] != 5 || p.Events["job.timeline"]["complete"] != 5 || p.JobsDay != 5 {
		t.Errorf("events %v jobs %d", p.Events, p.JobsDay)
	}
	if err := p.Validate(); err != nil {
		t.Error(err)
	}
}
