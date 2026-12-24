// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/events"
)

// A report as the eBPF plugin writes it (ebpf/internal/health).
const healthJSON = `{"v":1,"psi":true,
 "job":{"n":120,"psi":{"cpu_some":[40.5,80],"mem_some":[12,30],"mem_full":[6.5,20],"io_some":[20,50],"io_full":[11,40]},
  "stall_ms":{"mem_full":9000},"disk":{"await_p95_ms":25.5,"await_max_ms":90,"util_p95_pct":95,"ops":100000},
  "dns":{"n":400,"fail":8,"nx":20,"timeout":3,"p95_ms":150,"max_ms":5000},
  "tcp":{"n":200,"fail":5,"superseded":40,"ipv6_lost":3,"refused":1,"timeout":4,"resets":2,"retrans":50,"segs":1000,"connect_p95_ms":250,"connect_max_ms":3000}},
 "steps":[{"step":"build","n":100,"psi":{"mem_full":[8,20]}},{"step":"bad\u0000id","n":1}],
 "groups":[{"host":"registry.npmjs.org","dns":{"n":10,"fail":0,"p95_ms":5,"max_ms":9}},
           {"host":"secret.acme.example","tcp":{"n":1,"fail":0,"retrans":0,"segs":1,"connect_p95_ms":1,"connect_max_ms":1}}]}`

func validGroup(g string) bool { return g == "registry.npmjs.org" || g == "other-public" }

func TestParseHealth(t *testing.T) {
	h, ok := ParseHealth(healthJSON, validGroup)
	if !ok {
		t.Fatal("not ok")
	}
	if h.Job.PSI["mem_full"] != [2]float64{6.5, 20} || h.Job.Disk.AwaitP95MS != 25.5 || h.Job.DNS.N != 400 || h.Job.TCP.Retrans != 50 || h.Job.TCP.Superseded != 40 || h.Job.TCP.IPv6Lost != 3 {
		t.Fatalf("job %+v", h.Job)
	}
	// A step with a bad id and a group outside the list are dropped.
	if len(h.Steps) != 1 || h.Steps[0].Step != "build" {
		t.Fatalf("steps %+v", h.Steps)
	}
	if len(h.Groups) != 1 || h.Groups[0].Host != "registry.npmjs.org" {
		t.Fatalf("groups %+v", h.Groups)
	}
	f := h.Flat()
	for k, want := range map[string]float64{"psi_mem_full_p95": 6.5, "psi_io_full_p95": 11, "psi_cpu_some_p95": 40.5,
		"disk_await_p95_ms": 25.5, "dns_p95_ms": 150, "dns_fail_pct": 2, "tcp_connect_p95_ms": 250, "tcp_fail_pct": 2.5,
		"tcp_retrans_pct": 5, "dns_lookups": 400, "tcp_connections": 200} {
		if f[k] != want {
			t.Errorf("%s = %v, want %v", k, f[k], want)
		}
	}
}

func TestParseHealthBad(t *testing.T) {
	for name, s := range map[string]string{
		"empty":   "",
		"garbage": "{not json",
		"version": `{"v":2,"job":{}}`,
		"big":     `{"v":1,"job":{},"x":"` + strings.Repeat("a", 20000) + `"}`,
	} {
		if _, ok := ParseHealth(s, validGroup); ok {
			t.Errorf("%s: ok", name)
		}
	}
	// Values out of range are clamped, not trusted.
	h, ok := ParseHealth(`{"v":1,"job":{"psi":{"mem_full":[500,-3],"evil_key":[1,1]},"dns":{"n":5,"fail":9,"p95_ms":-1,"max_ms":1e12}}}`, validGroup)
	if !ok {
		t.Fatal("not ok")
	}
	if h.Job.PSI["mem_full"] != [2]float64{100, 0} || len(h.Job.PSI) != 1 {
		t.Errorf("psi %v", h.Job.PSI)
	}
	if h.Job.DNS.Fail != 5 || h.Job.DNS.P95MS != 0 || h.Job.DNS.MaxMS != MaxHealthMS {
		t.Errorf("dns %+v", h.Job.DNS)
	}
}

func TestGuestHealth(t *testing.T) {
	g := ParseGuest(map[string]string{AttrHealth: healthJSON})
	if g.Health == nil || g.Health.Job.DNS.N != 400 {
		t.Fatalf("%+v", g.Health)
	}
	if ParseGuest(nil).Health != nil {
		t.Fatal("health without the attribute")
	}
	// ParseGuest does not know the host list: the caller keeps the valid
	// groups.
	if len(g.Health.Groups) != 2 {
		t.Fatalf("groups before the check %+v", g.Health.Groups)
	}
	g.Health.KeepGroups(validGroup)
	if len(g.Health.Groups) != 1 || g.Health.Groups[0].Host != "registry.npmjs.org" {
		t.Fatalf("groups %+v", g.Health.Groups)
	}
	g.Health.KeepGroups(nil)
	if len(g.Health.Groups) != 0 {
		t.Fatalf("nil check keeps %+v", g.Health.Groups)
	}
}

// The marks of a cut report. A plugin of 1.2.0 or older sends steps_cut
// with no count. The parser also counts the steps over its own limit.
func TestParseHealthStepsCut(t *testing.T) {
	steps := func(n int) string {
		return `"steps":[` + strings.TrimSuffix(strings.Repeat(`{"step":"s","wall_ms":5},`, n), ",") + `]`
	}
	for _, c := range []struct {
		name, in                string
		cut                     bool
		kept, dropped, noSample int
	}{
		{"full", `{"v":1,` + steps(3) + `}`, false, 3, 0, 0},
		{"old plugin", `{"v":1,"steps_cut":true,` + steps(3) + `}`, true, 3, 0, 0},
		{"new plugin", `{"v":1,"steps_cut":true,"steps_dropped":4,"samples_dropped":2,` + steps(3) + `}`, true, 3, 4, 2},
		{"bad counts", `{"v":1,"steps_dropped":-4,"samples_dropped":99,` + steps(3) + `}`, false, 3, 0, 3},
		{"count with no mark", `{"v":1,"steps_dropped":4,` + steps(3) + `}`, true, 3, 4, 0},
		{"over the limit of the parser", `{"v":1,"steps_cut":true,"steps_dropped":4,` + steps(maxHealthSteps+5) + `}`, true, maxHealthSteps, 9, 0},
		{"no samples, over the limit of the parser", `{"v":1,"samples_dropped":65,` + steps(maxHealthSteps+5) + `}`, true, maxHealthSteps, 5, maxHealthSteps},
	} {
		h, ok := ParseHealth(c.in, nil)
		if !ok || h.StepsCut != c.cut || len(h.Steps) != c.kept || h.StepsDropped != c.dropped || h.SamplesDropped != c.noSample {
			t.Errorf("%s: ok %v cut %v steps %d dropped %d samples %d, want %+v", c.name, ok, h.StepsCut, len(h.Steps), h.StepsDropped, h.SamplesDropped, c)
		}
	}
}

func TestSummarizeStepsCut(t *testing.T) {
	var rs []events.Record
	for _, d := range []map[string]any{
		{"v": 1.0}, {"v": 1.0, "steps_cut": true}, {"v": 1.0, "steps_cut": true, "steps_dropped": 7.0},
	} {
		rs = append(rs, events.Record{Event: string(events.JobTimeline), Reason: "complete", Details: map[string]any{DetailHealth: d}})
	}
	if rep := Summarize(rs); rep.HealthJobs != 3 || rep.StepsCutJobs != 2 {
		t.Errorf("health jobs %d, steps cut jobs %d", rep.HealthJobs, rep.StepsCutJobs)
	}
}

func TestSummarizeHealth(t *testing.T) {
	var rs []events.Record
	for i := range 10 {
		h, _ := ParseHealth(healthJSON, validGroup)
		h.Job.PSI["mem_full"] = [2]float64{float64(i), 20}
		// The record as Cloud Logging returns it: JSON numbers as float64.
		b, _ := json.Marshal(h)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		rs = append(rs, events.Record{Event: string(events.JobTimeline), Reason: "complete",
			Details: map[string]any{DetailPhases: map[string]any{"job": 1000.0}, DetailHealth: m}})
	}
	rs = append(rs, events.Record{Event: string(events.JobTimeline), Reason: "complete"}) // no health
	rep := Summarize(rs)
	if rep.HealthJobs != 10 {
		t.Fatalf("health jobs %d", rep.HealthJobs)
	}
	var mem *HealthStat
	for i := range rep.Health {
		if rep.Health[i].Key == "psi_mem_full_p95" {
			mem = &rep.Health[i]
		}
	}
	if mem == nil || mem.N != 10 || mem.P50 != 4 || mem.P95 != 9 {
		t.Fatalf("mem %+v", mem)
	}
}
