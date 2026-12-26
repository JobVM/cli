// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// TestTodos: what stops jobs is first, then what costs, then advice. The
// checks of one subject and one kind are one line.
func TestTodos(t *testing.T) {
	r := func(id string, s provider.Status) Report {
		return Report{ID: id, Result: provider.Result{Status: s, Reason: id}}
	}
	unknown := r("gcp.apis", provider.Fail)
	unknown.Impact = ImpactUnknown
	got := ""
	for _, x := range Todos([]Report{r("gcp.cost-accuracy", provider.Warn), r("gcp.license", provider.Fail), r("gcp.quota-headroom", provider.Warn), r("gcp.run", provider.Pass), r("gcp.cache", provider.Fail), unknown,
		r("gh.stuck", provider.Warn), r("gitlab.rotation", provider.Warn), r("gcp.provisioning", provider.Fail), r("gcp.janitor", provider.Fail), r("gcp.quota", provider.Warn), r("gcp.egress", provider.Fail), r("gcp.images", provider.Skip), r("unknown.check", provider.Warn)}) {
		got += string(x.Kind) + ":" + x.ID
		for _, s := range x.Same {
			got += "+" + s.ID
		}
		got += " "
	}
	want := "stops_jobs:gcp.provisioning stops_jobs:gcp.janitor stops_jobs:gcp.egress stops_jobs:gh.stuck stops_jobs:gitlab.rotation costs:gcp.cache costs:gcp.apis costs:gcp.quota-headroom+gcp.quota advice:gcp.license advice:gcp.cost-accuracy advice:unknown.check "
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// TestStopsJobs: no check below "Stops jobs" tells that the jobs run.
func TestStopsJobs(t *testing.T) {
	soon := map[string]bool{"gitlab.rotation": true} // the text tells that they stop later
	for id, i := range impacts {
		for st, text := range map[provider.Status]string{provider.Fail: i.fail, provider.Warn: i.warn} {
			r := Report{ID: id, Result: provider.Result{Status: st, Impact: text}}
			if text == "" || KindOf(r) != StopsJobs {
				continue
			}
			soon := soon[id] && st == provider.Warn
			if soon && !strings.Contains(text, "stop") {
				t.Errorf("%s does not tell that jobs stop later: %s", id, text)
			}
			if !soon && (strings.HasPrefix(text, "Your jobs run") || strings.HasPrefix(text, startsLater) || strings.Contains(text, "without their data")) {
				t.Errorf("%s %s does not stop jobs: %s", st, id, text)
			}
		}
	}
	for _, id := range []string{"gcp.janitor", "gcp.webhook-intake", "gcp.boot-failures", "aws.scheduler"} {
		if k := KindOf(Report{ID: id, Result: provider.Result{Status: provider.Fail}}); k != StopsJobs {
			t.Errorf("%s: %s", id, k)
		}
	}
}

// TestOldHost: an old runner version stops the jobs at some time, which can be far
// away.
func TestOldHost(t *testing.T) {
	for st, want := range map[provider.Status]TodoKind{provider.Fail: StopsJobs, provider.Warn: CostsMore} {
		r := Report{ID: "gh.host", Result: provider.Result{Status: st}}
		if Complete(&r); KindOf(r) != want {
			t.Errorf("%s: %s", st, KindOf(r))
		}
	}
}

// TestTodoLists: each check of the lists exists, with a text for its state.
func TestTodoLists(t *testing.T) {
	for _, id := range slices.Concat(failCosts, warnStops, warnCosts, slices.Concat(sameSubject...)) {
		if _, ok := impacts[id]; !ok {
			t.Errorf("no check %s", id)
		}
	}
	for _, id := range failCosts {
		if impacts[id].fail == "" {
			t.Errorf("%s has no FAIL", id)
		}
	}
	for _, id := range slices.Concat(warnStops, warnCosts) {
		if impacts[id].warn == "" {
			t.Errorf("%s has no WARN", id)
		}
	}
}
