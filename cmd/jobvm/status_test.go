// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
)

// jobvm status reads the task queues from the controller: the module adds
// a random suffix to the queue names and makes one queue for each shard.
// The old guess NAME-tasks gave HTTP 404 on each install.
func TestStatusQueuesFromController(t *testing.T) {
	f := newFakeAPI()
	f.get["https://compute.googleapis.com/compute/v1/projects/acme-ci-123/aggregated/instances"] = map[string]any{"items": map[string]any{}}
	q := "projects/acme-ci-123/locations/us-central1/queues/"
	f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services/ci-controller"] = map[string]any{
		"name": "projects/acme-ci-123/locations/us-central1/services/ci-controller",
		"template": map[string]any{"containers": []any{map[string]any{"image": "img", "env": []any{
			map[string]any{"name": "JOBVM_TASKS_QUEUE", "value": q + "ci-tasks-ab12," + q + "ci-tasks-ab12-1"},
		}}}}}
	f.get["https://cloudtasks.googleapis.com/v2/"+q+"ci-tasks-ab12/tasks"] = map[string]any{"tasks": []any{
		map[string]any{"name": q + "ci-tasks-ab12/tasks/t1", "dispatchCount": 2, "createTime": "2026-12-05T08:00:00Z"},
	}}
	f.get["https://cloudtasks.googleapis.com/v2/"+q+"ci-tasks-ab12-1/tasks"] = map[string]any{"tasks": []any{}}
	var out bytes.Buffer
	c := common{provider: "gcp", project: "acme-ci-123", region: "us-central1", name: "ci"}
	now := time.Date(2026, 12, 5, 8, 10, 0, 0, time.UTC)
	if err := printStatus(context.Background(), f, nil, "", c, &out, now); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, want := range []string{"Tasks in the 2 task queues of ci: 1", "t1 tries 2 age 10m"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "404") {
		t.Errorf("a queue was not found:\n%s", s)
	}
}

// The queued jobs of jobvm status are the jobs that this install takes:
// the env of the job label is the env of the controller (as gh.latency
// and gh.stuck count).
func TestStatusQueuedJobsEnv(t *testing.T) {
	created := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v any
		switch r.URL.Path {
		case "/repos/acme/a/actions/runs":
			v = map[string]any{"workflow_runs": []any{map[string]any{"id": 1}}}
			if r.URL.Query().Get("status") == "in_progress" {
				v = map[string]any{"workflow_runs": []any{}}
			}
		case "/repos/acme/a/actions/runs/1/jobs":
			v = map[string]any{"jobs": []any{
				map[string]any{"id": 11, "name": "default", "status": "queued", "labels": []string{"jobvm/cpu=2"}, "created_at": created},
				map[string]any{"id": 12, "name": "staging", "status": "queued", "labels": []string{"jobvm/cpu=2/env=staging"}, "created_at": created},
			}}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(srv.Close)
	run := func(env string) string {
		t.Helper()
		f := newFakeAPI()
		f.get["https://compute.googleapis.com/compute/v1/projects/acme-ci-123/aggregated/instances"] = map[string]any{"items": map[string]any{}}
		envs := []any{}
		if env != "" {
			envs = append(envs, map[string]any{"name": "JOBVM_ENV", "value": env})
		}
		f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services/ci-controller"] = map[string]any{
			"name":     "projects/acme-ci-123/locations/us-central1/services/ci-controller",
			"template": map[string]any{"containers": []any{map[string]any{"image": "img", "env": envs}}}}
		var out bytes.Buffer
		c := common{provider: "gcp", project: "acme-ci-123", region: "us-central1", name: "ci", repos: multi{"acme/a"}}
		if err := printStatus(context.Background(), f, &core.GH{BaseURL: srv.URL}, "tok", c, &out, created.Add(10*time.Minute)); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if s := run(""); !strings.Contains(s, "Queued jobs in acme/a: 1") || !strings.Contains(s, "11 default") || strings.Contains(s, "12 staging") {
		t.Errorf("default env:\n%s", s)
	}
	if s := run("staging"); !strings.Contains(s, "Queued jobs with env=staging in acme/a: 1") || !strings.Contains(s, "12 staging") || strings.Contains(s, "11 default") {
		t.Errorf("env staging:\n%s", s)
	}
}

// The name of a queued job is text of the author of a workflow, also of a
// pull request from a fork. It must not send escape codes to the terminal.
func TestStatusHostileJobName(t *testing.T) {
	created := time.Date(2026, 12, 5, 8, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		v := map[string]any{"workflow_runs": []any{map[string]any{"id": 1}}}
		if strings.HasSuffix(r.URL.Path, "/jobs") {
			v = map[string]any{"jobs": []any{map[string]any{"id": 11, "name": "\x1b[2J\x1b]0;x\x07build\u202e", "status": "queued", "labels": []string{"jobvm"}, "created_at": created}}}
		} else if r.URL.Query().Get("status") == "in_progress" {
			v = map[string]any{"workflow_runs": []any{}}
		}
		_ = json.NewEncoder(w).Encode(v)
	}))
	t.Cleanup(srv.Close)
	f := newFakeAPI()
	f.get["https://compute.googleapis.com/compute/v1/projects/acme-ci-123/aggregated/instances"] = map[string]any{"items": map[string]any{}}
	f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services/ci-controller"] = map[string]any{
		"name": "projects/acme-ci-123/locations/us-central1/services/ci-controller", "template": map[string]any{"containers": []any{map[string]any{"image": "img"}}}}
	var out bytes.Buffer
	c := common{provider: "gcp", project: "acme-ci-123", region: "us-central1", name: "ci", repos: multi{"acme/a"}}
	if err := printStatus(context.Background(), f, &core.GH{BaseURL: srv.URL}, "tok", c, &out, created.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if s := out.String(); !strings.Contains(s, "build") || strings.ContainsAny(s, "\x1b\x07\u202e") {
		t.Errorf("escape codes: %q", s)
	}
}

// The tables of the reports show names of workflows and jobs with dash.
func TestDashHostileName(t *testing.T) {
	if s := dash("a\x1b[2Jb\nc"); s != "a [2Jb c" {
		t.Errorf("dash: %q", s)
	}
}
