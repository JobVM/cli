// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func TestParseStages(t *testing.T) {
	cases := map[string]string{
		"":                  "deployed,github,first-job",
		"all":               "preflight,deployed,github,first-job",
		"preflight":         "preflight",
		"github, first-job": "github,first-job",
	}
	for in, want := range cases {
		got, err := ParseStages(in)
		if err != nil {
			t.Fatal(in, err)
		}
		var s []string
		for _, x := range got {
			s = append(s, string(x))
		}
		if strings.Join(s, ",") != want {
			t.Errorf("%q: %v", in, s)
		}
	}
	if _, err := ParseStages("deploy"); err == nil {
		t.Error("bad stage accepted")
	}
}

func TestStageSelection(t *testing.T) {
	ids := map[string]Stage{
		"pre.gcp.iam": Preflight, "pre.hl.kvm": Preflight,
		"gcp.apis": Deployed, "gcp.quota": Deployed, "hl.controller": Deployed,
		"gh.cli-token": GitHub, "gh.auth": GitHub, "gh.checks-permission": GitHub, "gh.workflow-run-event": GitHub, "gh.runner-scope": GitHub, "gh.repo-access": GitHub, "gh.webhook": GitHub, "gh.deliveries": GitHub,
		"gh.latency": FirstJob, "gh.stuck": FirstJob, "gh.run-test": FirstJob,
	}
	var checks []provider.Check
	for id, st := range ids {
		if got := StageOf(id); got != st {
			t.Errorf("%s: %s, want %s", id, got, st)
		}
		checks = append(checks, provider.Check{ID: id})
	}
	sel := SelectStages(checks, []Stage{GitHub})
	if len(sel) != 8 {
		t.Errorf("github stage: %d checks", len(sel))
	}
	if n := len(SelectStages(checks, DefaultStages)); n != len(ids)-2 {
		t.Errorf("default stages: %d checks", n)
	}
}

func TestNextStep(t *testing.T) {
	sc := StepContext{Provider: "gcp", Flags: "--project p --region r", Repos: []string{"acme/app"}}
	failed := []Report{{ID: "pre.gcp.iam", Result: provider.Result{Status: provider.Fail}}}
	if s := NextStep([]Stage{Preflight}, failed, sc); !strings.Contains(s, "pre.gcp.iam") || !strings.Contains(s, "--stage preflight") {
		t.Error(s)
	}
	ok := []Report{{ID: "x", Result: provider.Result{Status: provider.Pass}}}
	// The preflight step names both paths: jobvm install and the manual
	// terraform commands of jobvm init.
	if s := NextStep([]Stage{Preflight}, ok, sc); !strings.HasPrefix(s, "with jobvm install: run the same jobvm install command again") ||
		!strings.Contains(s, "With jobvm init: in the folder from jobvm init: terraform init") {
		t.Errorf("preflight: %q", s)
	}
	want := map[Stage]string{
		Preflight: "terraform apply", Deployed: "--stage github --repo acme/app",
		GitHub: "--stage first-job --repo acme/app", FirstJob: "--stage github,first-job --repo acme/app",
	}
	for st, w := range want {
		if s := NextStep([]Stage{st}, ok, sc); !strings.Contains(s, w) {
			t.Errorf("%s: %q has no %q", st, s, w)
		}
	}
	// The first-job stage alone does not check the GitHub access: it
	// names the gap and does not say "the install works".
	if s := NextStep([]Stage{FirstJob}, ok, sc); strings.Contains(s, "the install works") ||
		!strings.Contains(s, "x PASS") || !strings.Contains(s, "did not check the GitHub access") {
		t.Errorf("first-job alone: %q", s)
	}
	if s := NextStep([]Stage{GitHub, FirstJob}, ok, sc); !strings.Contains(s, "the install works") {
		t.Errorf("github and first-job: %q", s)
	}
	if s := NextStep(DefaultStages, ok, sc); !strings.Contains(s, "the install works") {
		t.Errorf("default stages: %q", s)
	}
	// This run did not read the secrets of the install (--only): the next
	// step must not tell the setup of the GitHub App.
	for _, rs := range [][]Report{ok, {{ID: "gcp.secrets", Result: provider.Result{Status: provider.Skip}}}} {
		if s := NextStep([]Stage{Deployed}, rs, sc); strings.Contains(s, "setup_url") || strings.Contains(s, "App mode") || !strings.HasSuffix(s, "check the GitHub side: jobvm doctor --provider gcp --project p --region r --stage github --repo acme/app") {
			t.Errorf("deployed, no secrets check: %q", s)
		}
	}
	// The setup_url command has -chdir: doctor runs in any folder.
	noApp := []Report{{ID: "gcp.secrets", Result: provider.Result{Status: provider.Pass}}}
	if s := NextStep([]Stage{Deployed}, noApp, sc); !strings.Contains(s, "`terraform -chdir=DIR output -raw setup_url` (DIR: the folder from jobvm init)") {
		t.Errorf("deployed, no dir: %q", s)
	}
	sd := sc
	sd.Dir = "out/fresh5"
	if s := NextStep([]Stage{Deployed}, noApp, sd); !strings.Contains(s, "`terraform -chdir=out/fresh5 output -raw setup_url`") {
		t.Errorf("deployed, dir: %q", s)
	}
	// The App exists for a long time: no setup page.
	for d, setup := range map[string]bool{"JOBVM_GITHUB_APP: jobvm-github-app, 2 versions, newest 33d ago": false,
		"JOBVM_GITHUB_APP: jobvm-github-app, 1 versions, newest 1h ago": true, "GITHUB_TOKEN: jobvm-github-token, 1 versions, newest 1h ago": false} {
		rs := []Report{{ID: "gcp.secrets", Result: provider.Result{Status: provider.Pass, Details: []string{d}}}}
		if s := NextStep([]Stage{Deployed}, rs, sd); strings.Contains(s, "setup_url") != setup || !strings.Contains(s, "--stage github --repo acme/app") {
			t.Errorf("deployed, %s: %q", d, s)
		}
	}
	// A folder with a space is quoted.
	sd.Dir = "/Users/a b/jobvm install"
	if s := NextStep([]Stage{Deployed}, noApp, sd); !strings.Contains(s, "`terraform -chdir='/Users/a b/jobvm install' output -raw setup_url`") {
		t.Errorf("deployed, dir with a space: %q", s)
	}
	sc.IaC = "tofu"
	if s := NextStep([]Stage{Preflight}, ok, sc); !strings.Contains(s, "tofu apply tfplan") || strings.Contains(s, "terraform") {
		t.Errorf("tofu: %q", s)
	}
	if s := NextStep([]Stage{Preflight}, ok, StepContext{Provider: "homelab"}); !strings.Contains(s, "docker compose") || !strings.Contains(s, "INCUS_ADMIN_GID=") {
		t.Error(s)
	}
	// The rerun of a failed github stage keeps --repo: without it, the
	// stage checks no repository hook and no delivery.
	if s := NextStep([]Stage{GitHub}, failed, sc); !strings.HasSuffix(s, "--stage github --repo acme/app") {
		t.Errorf("github rerun: %q", s)
	}
	if s := NextStep([]Stage{Deployed}, failed, sc); strings.Contains(s, "--repo") {
		t.Errorf("deployed rerun: %q", s)
	}
	// An install with another env needs env=ENV in the label of the first
	// job. Else the install with the default env takes the job.
	sc.Env = "staging"
	if s := NextStep([]Stage{GitHub}, ok, sc); !strings.Contains(s, "runs-on: jobvm/cpu=2/env=staging`") {
		t.Errorf("env label: %q", s)
	}
	sc.Env = "production"
	if s := NextStep([]Stage{GitHub}, ok, sc); !strings.Contains(s, "runs-on: jobvm/cpu=2`") {
		t.Errorf("default env label: %q", s)
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"out/fresh5":       "out/fresh5",
		"C:/jobvm-install": "C:/jobvm-install",
		"":                 "''",
		"~/x":              "'~/x'",
		"/Users/a b/x":     "'/Users/a b/x'",
		"it's":             `'it'\''s'`,
		"$(rm -rf x)":      "'$(rm -rf x)'",
	} {
		if got := ShellQuote(in); got != want {
			t.Errorf("ShellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNextStepBundleHint(t *testing.T) {
	sc := StepContext{Provider: "gcp", Repos: []string{"acme/app"}}
	rep := func(id string, st provider.Status, reason, fix string, details ...string) Report {
		return Report{ID: id, Result: provider.Result{Status: st, Reason: reason, Fix: fix, Details: details}}
	}
	cases := []struct {
		name string
		rs   []Report
		hint bool
	}{
		{"pass", []Report{rep("gcp.cache", provider.Pass, "bucket ok", "", "bundle x64: 10 bytes, 1h old")}, false},
		{"skip", []Report{rep("gcp.cache", provider.Skip, "cache is off", "")}, false},
		{"lifecycle warn", []Report{rep("gcp.cache", provider.Warn, "no rule for unfinished uploads", "add a Delete rule")}, false},
		{"bundle missing", []Report{rep("gcp.cache", provider.Warn, "cache bundle missing for x64", "cache/build-bundle.sh out gs://b/jobvm-cache/v1/")}, true},
		{"bundle missing in details", []Report{rep("gcp.cache", provider.Warn, "no rule for unfinished uploads", "add a Delete rule", "bundle arm64: missing; jobs use the GitHub cache")}, true},
	}
	for _, c := range cases {
		s := NextStep([]Stage{Deployed}, c.rs, sc)
		if got := strings.HasPrefix(s, "first check the cache bundle"); got != c.hint {
			t.Errorf("%s: hint %v: %q", c.name, got, s)
		}
		if !strings.Contains(s, "--stage github --repo acme/app") {
			t.Errorf("%s: no github step: %q", c.name, s)
		}
	}
	s := NextStep([]Stage{Deployed}, cases[3].rs, sc)
	if !strings.Contains(s, "fix: cache/build-bundle.sh out gs://b/jobvm-cache/v1/") || !strings.Contains(s, "step 5") {
		t.Errorf("no fix in the hint: %q", s)
	}
	// A release install: the fix of gcp.cache tells about the copy of
	// the controller, and the hint does not tell the user to upload.
	copyFix := "The controller copies the bundles of its version from https://rel.example/r at start. Wait some minutes and run doctor again."
	s = NextStep([]Stage{Deployed}, []Report{rep("gcp.cache", provider.Warn, "cache bundle missing for x64", copyFix)}, sc)
	if !strings.HasPrefix(s, "first check the cache bundle") || !strings.Contains(s, "fix: "+copyFix) || strings.Contains(s, "upload") {
		t.Errorf("release install hint: %q", s)
	}
	// Other stages do not get the hint.
	if s := NextStep([]Stage{GitHub}, cases[3].rs, sc); strings.Contains(s, "bundle") {
		t.Errorf("github stage: %q", s)
	}
}

func TestDocJSON(t *testing.T) {
	rs := []Report{{ID: "a", Result: provider.Result{Status: provider.Warn, Reason: "r", Fix: "f"}}}
	var b bytes.Buffer
	if err := WriteDoc(&b, NewDoc(&provider.Install{Provider: "gcp", Name: "jobvm"}, []Stage{Deployed}, rs, "next")); err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(b.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if d["ok"] != true || d["next_step"] != "next" || d["summary"].(map[string]any)["warn"] != 1.0 {
		t.Errorf("%s", b.String())
	}
}

// fakeActions is a GitHub API with one workflow run and one job that
// starts at poll startAfter.
func fakeActions(t *testing.T, created time.Time, startAfter int32) (*httptest.Server, *int32) {
	var polls, dispatched int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/app", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"default_branch":"main"}`)
	})
	mux.HandleFunc("POST /repos/acme/app/actions/workflows/smoke.yml/dispatches", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		json.NewDecoder(r.Body).Decode(&in)
		if in["ref"] != "main" || r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(422)
			return
		}
		atomic.AddInt32(&dispatched, 1)
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /repos/acme/app/actions/workflows/smoke.yml/runs", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"workflow_runs":[{"id":7,"created_at":%q,"html_url":"https://x/7"}]}`, created.Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/acme/app/actions/runs/7/jobs", func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&polls, 1)
		start := "null" // GitHub sends null before the start
		status := "queued"
		if n >= startAfter {
			status, start = "in_progress", `"`+created.Add(40*time.Second).Format(time.RFC3339)+`"`
		}
		fmt.Fprintf(w, `{"jobs":[{"id":1,"name":"build","status":%q,"labels":["jobvm/cpu=2"],"created_at":%q,"started_at":%s}]}`,
			status, created.Format(time.RFC3339), start)
	})
	return httptest.NewServer(mux), &dispatched
}

func TestRunTest(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	srv, dispatched := fakeActions(t, now, 2)
	defer srv.Close()
	rt := &RunTest{GH: &GH{BaseURL: srv.URL}, Token: "tok", Repo: "acme/app", Workflow: "smoke.yml",
		Now: func() time.Time { return now }, Sleep: func(context.Context, time.Duration) error { return nil }}
	r := rt.Check().Run(context.Background())
	if r.Status != provider.Pass || *dispatched != 1 || !strings.Contains(strings.Join(r.Details, "\n"), "queue to start 40s") {
		t.Errorf("%+v", r)
	}
	if r := (&RunTest{GH: rt.GH, Repo: "acme/app", Workflow: "smoke.yml"}).Check().Run(context.Background()); r.Status != provider.Skip {
		t.Errorf("no token: %+v", r)
	}
	if r := (&RunTest{GH: rt.GH, Token: "tok", Repo: "acme/app"}).Check().Run(context.Background()); r.Status != provider.Fail {
		t.Errorf("no workflow: %+v", r)
	}
	// A run that never starts ends with FAIL at the deadline.
	clock := now
	stuck := &RunTest{GH: rt.GH, Token: "tok", Repo: "acme/app", Workflow: "smoke.yml", Timeout: time.Minute, Ref: "main",
		Now:   func() time.Time { return clock },
		Sleep: func(context.Context, time.Duration) error { clock = clock.Add(2 * time.Minute); return nil }}
	srv2, _ := fakeActions(t, now, 100)
	defer srv2.Close()
	stuck.GH = &GH{BaseURL: srv2.URL}
	// The first jobs poll is queued; then the clock passes the deadline.
	if r := stuck.Check().Run(context.Background()); r.Status != provider.Fail {
		t.Errorf("stuck: %+v", r)
	}
}
