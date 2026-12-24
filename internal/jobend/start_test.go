// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/events"
)

func TestStartOf(t *testing.T) {
	usual := func(more map[string]any) map[string]any {
		m := map[string]any{"github_webhook": 700.0, "queue_task": 400.0, "vm_insert": 11000.0, "vm_provision": 1500.0, "guest_boot": 3400.0,
			"runner_register": 6400.0, "github_assign": 800.0, "job": 1e6, "vm_delete": 1e5}
		for k, v := range more {
			m[k] = v
		}
		return m
	}
	tl := func(phases map[string]any, more map[string]any) events.Record {
		d := map[string]any{"phases_ms": phases}
		for k, v := range more {
			d[k] = v
		}
		return events.Record{Event: "job.timeline", Reason: "complete", JobID: "9", Duration: 25000, Details: d}
	}
	ev := func(name, reason string) events.Record { return events.Record{Event: name, Reason: reason, JobID: "9"} }
	for _, c := range []struct {
		name string
		rs   []events.Record
		slow bool
		ms   int64
		top  string
		why  string
	}{
		{"usual", []events.Record{tl(usual(nil), nil)}, false, 24200, "vm_insert", "no measured phase is slower than usual"},
		{"slow insert", []events.Record{tl(usual(map[string]any{"vm_insert": 51785.0}), nil)}, true, 64985, "vm_insert", "needed 51.8 s to make the VM. A usual cause is a runner image"},
		{"no machine", []events.Record{tl(usual(map[string]any{"vm_insert": 51785.0}), nil), ev("launch.fallback", "other_zone")}, true, 64985, "vm_insert", "The first choice had no free machine"},
		{"quota wait", []events.Record{tl(usual(map[string]any{"queue_task": 200000.0}), map[string]any{"wait_ms_by_reason": map[string]any{"quota": 190000.0, "max_vms": 5000.0}})}, true, 223800, "queue_task", "the job waited 3m10s for a launch: a quota of the cloud project was full"},
		{"the slowest phase is usual", []events.Record{tl(usual(map[string]any{"vm_insert": 20000.0, "guest_boot": 18000.0}), nil)}, true, 47800, "vm_insert", "the operating system of the VM needed 18.0 s"},
		{"swap", []events.Record{tl(map[string]any{"vm_insert": 51785.0, "github_assign": 100.0}, map[string]any{"swap_of": 5.0, "missing": "github_webhook"})}, true, 25000, "vm_insert", "the job ran on the VM of the job 5"},
		{"a missing phase", []events.Record{tl(map[string]any{"vm_insert": 9000.0}, map[string]any{"missing": "vm_provision"})}, false, 25000, "vm_insert", "The time of vm_provision is not known, so the phases do not add up"},
	} {
		s, ok := StartOf(c.rs)
		if !ok || s.Slow != c.slow || s.TotalMS != c.ms || s.Phases[0].Phase != c.top || !strings.Contains(s.Why, c.why) {
			t.Errorf("%s: %v %+v", c.name, ok, s)
		}
		for _, p := range s.Phases {
			if p.Phase == PhaseJob || p.Phase == PhaseVMDelete {
				t.Errorf("%s: phase %s", c.name, p.Phase)
			}
		}
	}
	none := tl(usual(nil), nil)
	none.Reason = string(events.NoRunner)
	if _, ok := StartOf([]events.Record{none, ev("launch.start", "vm")}); ok {
		t.Error("a job with no runner has a start")
	}
}

// The phases add up to the time of the start, or the text says why not.
func TestStartAddsUp(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		phases, missing := map[string]any{}, []string{}
		for _, p := range append([]string{PhaseRunnerSwap, PhaseJob}, StartPhases...) {
			if rnd.IntN(8) == 0 {
				missing = append(missing, p)
			} else {
				phases[p] = float64(rnd.IntN(60000))
			}
		}
		d := map[string]any{"phases_ms": phases}
		if len(missing) > 0 {
			d["missing"] = strings.Join(missing, ",")
		}
		if rnd.IntN(4) == 0 {
			d["swap_of"] = 5.0
		}
		if rnd.IntN(3) == 0 {
			d["wait_ms_by_reason"] = map[string]any{"quota": float64(rnd.IntN(90000))}
		}
		s, ok := StartOf([]events.Record{{Event: "job.timeline", Reason: "complete", JobID: "9", Duration: int64(rnd.IntN(200)) * 1000, Details: d}})
		sum := int64(0)
		for _, p := range s.Phases {
			sum += p.MS
		}
		if ok && sum != s.TotalMS && !strings.Contains(s.Why, "do not add up") && !strings.Contains(s.Why, "can start before this job") {
			t.Fatalf("the sum is %d: %+v, missing %v", sum, s, missing)
		}
	}
}

// Each phase has a text.
func TestPhaseTexts(t *testing.T) {
	for _, p := range append(append([]string{PhaseRunnerSwap}, StartPhases...), GitLabPhases[:7]...) {
		if usualMS[p] == 0 || !strings.Contains(phaseWhy(StartPhase{p, 60000}, nil), secs(60000)) {
			t.Errorf("phase %s has no text", p)
		}
	}
}
