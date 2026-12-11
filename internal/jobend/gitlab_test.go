// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"slices"
	"testing"
	"time"
)

func TestParseGuestGitLab(t *testing.T) {
	cases := []struct {
		v          string
		job, proj  int64
		withoutKey bool
	}{
		{v: "job=4242 project=380", job: 4242, proj: 380},
		{v: "job=4242", job: 4242},
		{v: "job=4242 project=-1", job: 4242},
		{v: "project=380"},
		{v: "job=x project=380"},
		{v: "job=-4 project=380"},
		{withoutKey: true},
	}
	for _, c := range cases {
		attrs := map[string]string{AttrGitLab: c.v}
		if c.withoutKey {
			attrs = nil
		}
		g := ParseGuest(attrs)
		if g.GitLabJob != c.job || g.GitLabProject != c.proj {
			t.Errorf("%q: job %d project %d, want %d %d", c.v, g.GitLabJob, g.GitLabProject, c.job, c.proj)
		}
	}
}

// The runner heartbeat (AttrGitLabAlive): Unix ms, a bad value is zero.
func TestParseGuestGitLabAlive(t *testing.T) {
	g := ParseGuest(map[string]string{AttrGitLabAlive: "t=1795000000123"})
	if want := time.UnixMilli(1795000000123).UTC(); !g.GitLabAlive.Equal(want) {
		t.Errorf("alive %v, want %v", g.GitLabAlive, want)
	}
	for _, v := range []string{"", "t=x", "t=5", "1795000000123"} {
		if g := ParseGuest(map[string]string{AttrGitLabAlive: v}); !g.GitLabAlive.IsZero() {
			t.Errorf("%q: alive %v", v, g.GitLabAlive)
		}
	}
}

func TestGitLabTimeline(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	p := Points{Created: at(0), Webhook: at(1), Launch: at(2), InsertDone: at(10), Kernel: at(12), Agent: at(20),
		Registered: at(30), Assigned: at(33), Ended: at(93), Deleted: at(150), Swap: true}
	tl := p.GitLabTimeline()
	want := map[string]int64{PhaseGitLabWebhook: 1000, PhaseQueueTask: 1000, PhaseVMInsert: 8000, PhaseVMProvision: 2000,
		PhaseGuestBoot: 8000, PhaseRunnerStart: 10000, PhaseGitLabAssign: 3000, PhaseJob: 60000, PhaseVMDelete: 57000}
	if len(tl.Phases) != len(want) || !tl.Complete() {
		t.Fatalf("phases %v missing %v", tl.Phases, tl.Missing)
	}
	for k, v := range want {
		if tl.Phases[k] != v {
			t.Errorf("%s = %d, want %d", k, tl.Phases[k], v)
		}
	}
	// A missing point gives the GitLab name in Missing; no GitHub name.
	p.Assigned = time.Time{}
	tl = p.GitLabTimeline()
	if !slices.Equal(tl.Missing, []string{PhaseGitLabAssign, PhaseJob}) {
		t.Errorf("missing %v", tl.Missing)
	}
	for _, n := range []string{PhaseGitHubWebhook, PhaseRunnerRegister, PhaseGitHubAssign} {
		if _, ok := tl.Phases[n]; ok {
			t.Errorf("GitHub phase %s in a GitLab timeline", n)
		}
	}
	if len(GitLabPhases) != len(Phases) {
		t.Errorf("%d GitLab phases, %d phases", len(GitLabPhases), len(Phases))
	}
}
