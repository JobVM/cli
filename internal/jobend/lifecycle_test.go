// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import "testing"

// The agent reports a runner that GitHub refused for its version
// (deprecated=1 in jobvm/facts), and a timeline with a live job start
// (watch=1: the agent writes job_start when the job starts, not only at
// the end).
func TestParseGuestLifecycle(t *testing.T) {
	g := ParseGuest(map[string]string{
		AttrTimeline: "kernel=1795428000000 agent=1795428004000 runner=1795428005000 watch=1 registered=1795428009000",
		AttrFacts:    "oom=0 rc=7 deprecated=1 done=1",
	})
	if !g.RunnerDeprecated || g.RunnerRC != 7 || !g.JobWatch || g.Registered.IsZero() || !g.JobStart.IsZero() {
		t.Errorf("guest %+v", g)
	}
	old := ParseGuest(map[string]string{
		AttrTimeline: "kernel=1795428000000 registered=1795428009000",
		AttrFacts:    "rc=1 deprecated=0 done=1",
	})
	if old.RunnerDeprecated || old.JobWatch {
		t.Errorf("old agent %+v", old)
	}
}

// The job flag of jobvm/facts (job=0|1): the agent writes it with done=1
// in one write. Only job=0 sets NoJob: job=1, no flag (an older agent)
// or a bad value do not.
func TestParseGuestJobFlag(t *testing.T) {
	for _, c := range []struct {
		facts string
		want  bool
	}{
		{"oom=0 job=0 done=1", true},
		{"oom=0 job=1 done=1", false},
		{"oom=0 done=1", false},
		{"oom=0 job=x done=1", false},
		{"", false},
	} {
		attrs := map[string]string{}
		if c.facts != "" {
			attrs[AttrFacts] = c.facts
		}
		if g := ParseGuest(attrs); g.NoJob != c.want {
			t.Errorf("facts %q: NoJob %v; want %v", c.facts, g.NoJob, c.want)
		}
	}
}
