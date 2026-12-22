// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlabtest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
)

// Each field of a hook and of a job that the fake sends is a field of the
// example of the GitLab documentation. So a test cannot pass with a field
// that GitLab does not have.
func TestFakeFieldsAreDocumented(t *testing.T) {
	f := New()
	defer f.Close()
	f.Projects["acme/web"] = 380
	f.Runners[7] = &Runner{ID: 7, Type: "project_type", OwnerID: 380, Description: "r", Tags: []string{"jobvm"}}
	f.Hooked("whsec_QUFB", time.Now)
	j := &Job{ID: 11, ProjectID: 380, RunnerID: 7, User: "dev", Tags: []string{"jobvm"}}
	f.Pipeline(j)

	keys := func(b []byte) map[string]any {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	check := func(what string, got, want map[string]any, more ...string) {
		for k := range got {
			if _, ok := want[k]; !ok && !slices.Contains(more, k) {
				t.Errorf("%s: the field %q is not in the documentation", what, k)
			}
		}
	}
	d := f.Take()
	if len(d) != 2 || d[0].Status != "created" || d[1].Status != "pending" {
		t.Fatalf("deliveries %+v", d)
	}
	hook, doc := keys(d[1].Body), keys(Payload("job_hook"))
	check("hook", hook, doc)
	check("hook project", hook["project"].(map[string]any), doc["project"].(map[string]any))
	check("hook runner", hook["runner"].(map[string]any), doc["runner"].(map[string]any))

	get := func(path string) map[string]any {
		rec := httptest.NewRecorder()
		f.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v4"+path, nil))
		return keys(rec.Body.Bytes())
	}
	job, jdoc := get("/projects/380/jobs/11"), keys(Payload("job"))
	check("job", job, jdoc)
	// The source has pipeline.source (lib/api/entities/ci/pipeline_basic.rb);
	// the example does not.
	check("job pipeline", job["pipeline"].(map[string]any), jdoc["pipeline"].(map[string]any), "source")
	// The source has groups for a group runner (runner_details.rb).
	check("runner", get("/runners/7"), keys(Payload("runner")), "groups")
}

// The client reads the examples of the documentation.
func TestClientReadsTheDocumentedPayloads(t *testing.T) {
	h, err := gitlab.ParseJobHook(Payload("job_hook"))
	if err != nil || h.BuildID != 1977 || h.BuildStatus != "created" || h.ProjectID != 380 || h.PipelineID != 2366 ||
		h.Path() != "gitlab-org/gitlab-test" || h.RetriesCount != 2 || h.Runner == nil || h.Runner.ID != 380987 {
		t.Fatalf("hook %+v %v", h, err)
	}
	var route string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(map[string]int{http.MethodGet: 200, http.MethodPost: 201}[r.Method])
		w.Write(Payload(route))
	}))
	defer srv.Close()
	c, ctx := &gitlab.Client{BaseURL: srv.URL}, context.Background()
	route = "job"
	if j, err := c.Job(ctx, "1", 8); err != nil || j.ID != 8 || j.Status != "failed" || j.Pipeline.ID != 6 || j.Pipeline.ProjectID != 1 ||
		j.User == nil || j.User.ID != 1 || len(j.TagList) != 2 || j.Finished().IsZero() || j.Runner != nil {
		t.Errorf("job %+v %v", j, err)
	}
	route = "job_retry"
	if j, err := c.RetryJob(ctx, "1", 1); err != nil || j.Status != "pending" || j.User != nil {
		t.Errorf("retry %+v %v", j, err)
	}
	route = "runner"
	if r, err := c.Runner(ctx, 6); err != nil || r.ID != 6 || r.Description != "test-1-20150125" || len(r.TagList) != 2 ||
		len(r.Projects) != 1 || r.Projects[0].PathWithNamespace != "gitlab-org/gitlab-foss" {
		t.Errorf("runner %+v %v", r, err)
	}
	route = "group_runners"
	if l, err := c.Runners(ctx, gitlab.GroupRunner, "acme"); err != nil || len(l) != 3 || l[2].RunnerType != "group_type" {
		t.Errorf("group runners %+v %v", l, err)
	}
	route = "runner_reset"
	if tok, err := c.ResetRunnerToken(ctx, 6); err != nil || tok == "" {
		t.Errorf("reset %v", err)
	}
	route = "user_runner_create"
	if r, err := c.CreateRunner(ctx, gitlab.RunnerSpec{Type: gitlab.GroupRunner, GroupID: 1, Tags: []string{"jobvm"}}); err != nil || r.ID != 9171 {
		t.Errorf("create %+v %v", r, err)
	}
}
