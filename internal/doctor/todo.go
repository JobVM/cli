// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"cmp"
	"slices"
	"strings"

	"github.com/jobvm/cli/provider"
)

// TodoKind is the effect of a problem, for the order of the list "What to do now".
type TodoKind string

// The kinds, the most urgent first.
const (
	StopsJobs  TodoKind = "stops_jobs" // jobs do not start, wait or fail, now or soon
	CostsMore  TodoKind = "costs"      // jobs are slower or can wait, money, or a risk
	OnlyAdvice TodoKind = "advice"     // the jobs run as usual
)

var todoKinds = []TodoKind{StopsJobs, CostsMore, OnlyAdvice}

// Title is the kind for a person.
func (k TodoKind) Title() string {
	switch k {
	case StopsJobs:
		return "Stops jobs, or can stop jobs"
	case CostsMore:
		return "Costs time or money, or is a risk"
	}
	return "Advice"
}

// A FAIL stops jobs, and a WARN is advice, but for the checks of these lists.
// A check whose impact starts with jobsGoOn is always advice.
var (
	failCosts = []string{"aws.vms", "aws.runner_role", "aws.imds", "gcp.controller-startup", "gcp.tasks-completion", "gcp.firewall", "gcp.cache", "gcp.registry-mirrors",
		"gcp.docker-cache", "gcp.vms", "gcp.sticky", "gcp.installs", "gcp.overflow-regions", "gcp.bundle-hash", "gcp.spend", "pre.gcp.installs", "hl.instances"}
	warnStops = []string{"gh.stuck", "gh.runner-scope", "gitlab.api", "gitlab.tokens", "gitlab.rotation", "gcp.tasks", "gcp.provisioning", "gcp.control", "gcp.repo-sa", "gcp.gitlab-image"}
	warnCosts = []string{"gh.host", "gh.latency", "gh.repo-access", "gh.webhook", "gh.deliveries", "gitlab.webhook", "gitlab.protected", "aws.lambda", "aws.queues", "aws.scheduler", "aws.vms", "aws.quota", "aws.runner_role",
		"gcp.run", "gcp.run-status", "gcp.controller-startup", "gcp.tasks-completion", "gcp.subnet", "gcp.egress", "gcp.firewall", "gcp.images", "gcp.quota", "gcp.quota-view", "gcp.disk-fast-quota",
		"gcp.quota-headroom", "gcp.cache", "gcp.registry-mirrors", "gcp.docker-cache", "gcp.vms", "gcp.sticky", "gcp.installs", "gcp.janitor", "gcp.worker-pools", "gcp.capacity-advice",
		"gcp.pool-advisor", "gcp.pool-repo-sa", "gcp.webhook-intake", "gcp.github-budget", "gcp.boot-failures", "gcp.features", "gcp.spend", "gcp.overflow-regions", "gcp.serverless-scaling",
		"gcp.scale-sets", "gcp.paid-logs", "hl.controller", "hl.instances"}
)

// sameSubject has the checks about one subject: one cause makes more than one
// of them bad, and a person corrects them together. They are one line only when
// they are of the same kind: a line below "Stops jobs" must be true for each check.
var sameSubject = [][]string{
	{"gcp.provisioning", "gcp.quota", "gcp.quota-headroom", "gcp.quota-view", "gcp.disk-fast-quota", "gcp.capacity-advice", "gcp.overflow-regions", "aws.quota"},
	{"gh.webhook", "gh.deliveries", "gcp.webhook-intake"},
	{"gcp.janitor", "gcp.vms", "gcp.tasks-completion"},
}

// KindOf is the effect of a report with FAIL or WARN.
func KindOf(r Report) TodoKind {
	fail := r.Status == provider.Fail
	switch {
	case r.Impact == ImpactUnknown && fail:
		return CostsMore // nobody knows: it must not hide a problem that stops jobs
	case r.Impact == ImpactUnknown, strings.HasPrefix(r.Impact, jobsGoOn):
		return OnlyAdvice
	case fail && slices.Contains(failCosts, r.ID), !fail && slices.Contains(warnCosts, r.ID):
		return CostsMore
	case fail, slices.Contains(warnStops, r.ID):
		return StopsJobs
	}
	return OnlyAdvice
}

// Todo is one line of the list "What to do now": a problem, and the other
// problems of the same subject.
type Todo struct {
	Kind TodoKind
	Report
	Same []Report
}

// Todos makes the list from the reports: the reports with FAIL and WARN, the
// most urgent first. In a kind, FAIL is first; else the order stays.
func Todos(rs []Report) []Todo {
	var bad []Todo
	for _, r := range rs {
		if r.Status == provider.Fail || r.Status == provider.Warn {
			Complete(&r) // an older stored result has no impact
			bad = append(bad, Todo{Kind: KindOf(r), Report: r})
		}
	}
	slices.SortStableFunc(bad, func(a, b Todo) int {
		n := func(t Todo) int {
			if t.Status == provider.Fail {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(slices.Index(todoKinds, a.Kind), slices.Index(todoKinds, b.Kind)), cmp.Compare(n(a), n(b)))
	})
	var out []Todo
	type subject struct {
		n    int
		kind TodoKind
	}
	at := map[subject]int{} // the line of a subject
	for _, t := range bad {
		s := subject{slices.IndexFunc(sameSubject, func(l []string) bool { return slices.Contains(l, t.ID) }), t.Kind}
		if i, ok := at[s]; ok && s.n >= 0 {
			out[i].Same = append(out[i].Same, t.Report)
			continue
		}
		at[s] = len(out)
		out = append(out, t)
	}
	return out
}
