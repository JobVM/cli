// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// twoRepos gives the same events for two repositories.
func twoRepos(t *testing.T) {
	t.Helper()
	old := eventSource
	t.Cleanup(func() { eventSource = old })
	at := time.Now().Add(-time.Hour)
	eventSource = func(_ context.Context, _ common, _ time.Time, event string, _ int, _ ...string) ([]events.Record, error) {
		var rs []events.Record
		for _, repo := range []string{"acme/web", "acme/web", "Acme/api"} {
			for _, n := range []string{"job.timeline", "job.failure", "job.usage", "cache.op"} {
				reason := map[string]string{"job.timeline": "complete", "job.failure": "job", "job.usage": "sampled", "cache.op": "miss"}[n]
				if event == "" || event == n {
					rs = append(rs, events.Record{Time: at, Event: n, Reason: reason, Repo: repo, JobID: "1", VM: "jobvm-1", Workflow: "ci", JobName: "build",
						Machine: "c3d-standard-8", Details: map[string]any{"phases_ms": map[string]any{"vm_insert": 1000.0, "job": 60000.0},
							"key": "go-1", "vcpus": 8.0, "cpu_p95_pm": 100.0, "mem_p95_mb": 100.0, "mem_max_mb": 100.0, "mem_total_mb": 32000.0, "samples": 50.0, "job_ms": 60000.0}})
				}
			}
		}
		if event == "" || event == "vm.deleted" {
			rs = append(rs, events.Record{Time: at, Event: "vm.deleted", Reason: "idle"})
		}
		return rs, nil
	}
}

// --repo filters each report. GitHub names have no case.
func TestRepoFilter(t *testing.T) {
	twoRepos(t)
	runOut := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if code, err := run(t.Context(), args, &out); err != nil || code != 0 {
			t.Fatalf("%v: %d %v", args, code, err)
		}
		return out.String()
	}
	for _, c := range []struct {
		args, all, api, kind string
	}{
		{"events --project proj-p1", ": 13\n", ": 4\n", "event"},
		{"timeline --project proj-p1", ": 3 jobs", ": 1 jobs", "job.timeline"},
		{"rightsize --project proj-p1", ": 3 sampled jobs", ": 1 sampled job in 1 group ", "job.usage"},
		{"cache report --project proj-p1", "3 job times", "1 job time,", "cache.op"},
	} {
		args := strings.Fields(c.args)
		if s := runOut(args...); !strings.Contains(s, c.all) {
			t.Errorf("%s: no %q in:\n%s", c.args, c.all, s)
		}
		s := runOut(append(args, "--repo", "acme/API")...)
		if !strings.Contains(s, c.api) || !strings.Contains(s, "acme/API") {
			t.Errorf("%s --repo: no %q in:\n%s", c.args, c.api, s)
		}
		if s := runOut(append(args, "--repo", "acme/API,acme/web")...); strings.Contains(s, c.api) {
			t.Errorf("%s with two repositories:\n%s", c.args, s)
		}
		if s := runOut(append(args, "--repo", "nobody/none")...); !strings.Contains(s, "No "+c.kind+" data of nobody/none in this time") {
			t.Errorf("%s with no data:\n%s", c.args, s)
		}
		var rep struct{ Repos []string }
		if err := json.Unmarshal([]byte(runOut(append(args, "--repo", "acme/API", "--json")...)), &rep); err != nil || len(rep.Repos) != 1 {
			t.Errorf("%s --json: %v %v", c.args, rep, err)
		}
	}
}

func TestRepoFilterOptimize(t *testing.T) {
	newFakeConsole(t)
	list := func(repo string) string {
		t.Helper()
		var out bytes.Buffer
		if code, err := run(t.Context(), []string{"optimize", "--project", "proj-p1", "--repo", repo}, &out); err != nil || code != 0 {
			t.Fatalf("%d %v", code, err)
		}
		return out.String()
	}
	if s := list("Acme/Web"); !strings.Contains(s, "f-0123456789ab") || strings.Contains(s, "f-ba9876543210") || !strings.Contains(s, "1 open finding:") {
		t.Errorf("one repository:\n%s", s)
	}
	if s := list("nobody/none"); !strings.Contains(s, "No findings of nobody/none") {
		t.Errorf("no finding:\n%s", s)
	}
	var out bytes.Buffer
	if code, err := run(t.Context(), []string{"optimize", "show", "f-0123456789ab", "--project", "proj-p1", "--repo", "acme/web"}, &out); code != 2 || err == nil || !strings.Contains(err.Error(), "--repo") {
		t.Errorf("show --repo: %d %v", code, err)
	}
}

// A command that cannot filter says so. Its help does not have the flag.
func TestNoSilentRepo(t *testing.T) {
	recordActions(t)
	for _, cmd := range []string{"usage", "spend status", "control status", "version", "upgrade", "uninstall", "license status",
		"telemetry show", "quota plan", "quota status", "quota request", "logs", "setup gitlab"} {
		args := append(strings.Fields(cmd), "--project", "proj-p1", "--repo", "acme/web")
		var out bytes.Buffer
		if code, err := run(t.Context(), args, &out); code != 2 || err == nil || !strings.Contains(err.Error(), "cannot filter by repository") {
			t.Errorf("%s: %d %v", cmd, code, err)
		}
		if h := cliHelp(t, append(strings.Fields(cmd), "-h")); strings.Contains(h, "-repo value") {
			t.Errorf("%s: the help has --repo", cmd)
		}
	}
}

// Some events have no repository. A report with --repo says that it leaves
// them out.
func TestEventsWithNoRepo(t *testing.T) {
	twoRepos(t)
	for _, c := range []struct{ args, want string }{
		{"events --project proj-p1 --repo acme/web", "Not in this report: 1 events with no repository (vm.deleted 1)"},
		{"events --project proj-p1 --repo acme/web --event job.usage", ""},
		{"events --project proj-p1", ""},
	} {
		var out bytes.Buffer
		if code, err := run(t.Context(), strings.Fields(c.args), &out); err != nil || code != 0 {
			t.Fatalf("%s: %d %v", c.args, code, err)
		}
		if s := out.String(); !strings.Contains(s, c.want) || c.want == "" && strings.Contains(s, "Not in this report") {
			t.Errorf("%s:\n%s", c.args, s)
		}
	}
	var out bytes.Buffer
	if _, err := run(t.Context(), strings.Fields("events --project proj-p1 --repo acme/web --json --list 99"), &out); err != nil {
		t.Fatal(err)
	}
	var rep eventsReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || rep.NoRepo["vm.deleted"] != 1 || rep.Read != 8 || len(rep.Events) != 8 {
		t.Errorf("%v: %s", err, out.String())
	}
}

// Another flag that starts with "repo" is only a wrong name.
func TestWrongRepoFlag(t *testing.T) {
	recordActions(t)
	for _, args := range []string{"cost --repos a/b", "events --repository a/b", "usage --repos a/b"} {
		var out bytes.Buffer
		if code, err := run(t.Context(), append(strings.Fields(args), "--project", "proj-p1"), &out); code != 2 || err == nil || !strings.Contains(err.Error(), "not defined: -repo") {
			t.Errorf("%s: %d %v", args, code, err)
		}
	}
}

// An empty value is a fault of a script, not "all repositories". main()
// makes 2 of the code 0 with an error (jobvm status).
func TestEmptyRepo(t *testing.T) {
	twoRepos(t)
	recordActions(t)
	for _, cmd := range []string{"events", "timeline", "rightsize", "cache report", "cost", "insights", "status", "doctor", "optimize"} {
		for _, v := range []string{"", " ", ","} {
			var out bytes.Buffer
			if code, err := run(t.Context(), append(strings.Fields(cmd), "--project", "proj-p1", "--repo", v), &out); code != 2 && code != 0 || err == nil || !strings.Contains(err.Error(), "the value is empty: give OWNER/REPO") {
				t.Errorf("%s --repo %q: %d %v", cmd, v, code, err)
			}
		}
	}
}
