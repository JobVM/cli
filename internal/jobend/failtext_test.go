// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// Each failure class has a text.
func TestWhyFailed(t *testing.T) {
	for _, c := range Classes {
		if w, ok := WhyFailed([]events.Record{{Event: "job.failure", Reason: string(c)}}); !ok || w.Reason == "" || w.Next == "" {
			t.Errorf("class %s has no text", c)
		}
	}
	if _, ok := WhyFailed([]events.Record{{Time: time.Now(), Event: "job.timeline"}}); ok {
		t.Error("a job with no failure has a reason")
	}
}

// The conclusion of the timeline tells a time limit, and a job with no
// step has no "a step failed".
func TestWhyFailedConclusion(t *testing.T) {
	of := func(class, conclusion string) (events.Why, bool) {
		return WhyFailed([]events.Record{{Event: "job.failure", Reason: class}, {Event: "job.timeline", Details: map[string]any{"conclusion": conclusion}}})
	}
	for _, class := range []string{"job", "cancelled"} {
		if w, ok := of(class, "timed_out"); !ok || !strings.Contains(w.Reason, "time limit") || strings.Contains(w.Reason, "step") {
			t.Errorf("%s: %v %+v", class, ok, w)
		}
	}
	if w, ok := of("disk_full", "timed_out"); !ok || !strings.Contains(w.Reason, "disk") {
		t.Errorf("disk full: %+v", w)
	}
	// With no timeline, the failure event has the conclusion.
	if w, ok := WhyFailed([]events.Record{{Event: "job.failure", Reason: "job", Details: map[string]any{"conclusion": "timed_out"}}}); !ok || !strings.Contains(w.Reason, "time limit") {
		t.Errorf("no timeline: %v %+v", ok, w)
	}
	if w, ok := of("job", "startup_failure"); ok {
		t.Errorf("a job that did not start: %+v", w)
	}
}

func TestJobPage(t *testing.T) {
	r := events.Record{Repo: "acme/app", RunID: "7", JobID: "9"}
	if s := JobPage("ghe.example.com", r); s != "https://ghe.example.com/acme/app/actions/runs/7/job/9" {
		t.Error(s)
	}
	for _, bad := range []events.Record{{Repo: "acme/app\x1b[2J", RunID: "7", JobID: "9"}, {Repo: "acme/app", RunID: "x", JobID: "9"}, {Repo: "a/b/c", RunID: "7", JobID: "9"}, {Repo: "acme/app", RunID: "7"}} {
		if s := JobPage("github.com", bad); s != "" {
			t.Errorf("%+v: %s", bad, s)
		}
	}
}

// TestReadTheOutput: the next step of a failed step is a command, with the
// repository. A GitLab job has none.
func TestReadTheOutput(t *testing.T) {
	r := events.Record{Event: "job.failure", Reason: "job", JobID: "99", Repo: "acme/web"}
	if w, _ := WhyFailed([]events.Record{r}); w.Next != "read the output of the failed step: `gh run view --job 99 --repo acme/web --log-failed`" {
		t.Errorf("%q", w.Next)
	}
	for _, x := range []events.Record{{Repo: "acme/web; rm", JobID: "99"}, {Repo: "acme/web"}, {Repo: "acme/web", JobID: "99", Details: map[string]any{"forge": "gitlab"}}} {
		x.Event, x.Reason = r.Event, r.Reason
		if w, _ := WhyFailed([]events.Record{x}); strings.Contains(w.Next, "gh ") || w.Next == "" {
			t.Errorf("%+v: %q", x, w.Next)
		}
	}
}

// The text of a runner crash tells only what the exit code and the facts
// prove.
func TestWhyRunnerCrashed(t *testing.T) {
	const noFault = ". It is not a fault of the cloud or of the job"
	for _, c := range []struct {
		code   any
		more   map[string]any
		reason string // the full reason, without an additional fact
	}{
		{139.0, nil, "the GitHub runner program crashed (exit code 139)" + noFault},
		{int64(139), map[string]any{"oom_kills": int64(0), "enospc": int64(0)}, "the GitHub runner program crashed (exit code 139)" + noFault},
		{139.0, map[string]any{"disk_full": true}, "the GitHub runner program crashed (exit code 139). The disk was full too"},
		{137.0, map[string]any{"disk_full": true}, "a kill signal stopped the GitHub runner program during the job (exit code 137). The disk was full too"},
		{139.0, map[string]any{"oom_kills": 1.0}, "the GitHub runner program crashed (exit code 139)"},
		{int64(134), nil, "the GitHub runner program crashed (exit code 134)"},
		{1.0, nil, "the GitHub runner program stopped with an error (exit code 1)"},
		{5.0, nil, "the GitHub runner program stopped with an error (exit code 5)"},
		{137.0, nil, "a kill signal stopped the GitHub runner program during the job (exit code 137)"},
		{nil, nil, "the GitHub runner program stopped before the job ended"},
	} {
		d := map[string]any{"conclusion": "failure"}
		maps.Copy(d, c.more)
		if c.code != nil {
			d["runner_crash"] = c.code
		}
		w, ok := WhyFailed([]events.Record{{Event: "job.failure", Reason: "runner_crashed", Details: d}})
		reason, _, _ := strings.Cut(w.Reason, ". An additional fact")
		if !ok || reason != c.reason || !strings.HasPrefix(w.Next, "run the job again") || w.Code != "runner_crashed" {
			t.Errorf("%v %v: %+v", c.code, c.more, w)
		}
	}
}
