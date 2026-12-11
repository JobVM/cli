// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRefExistsAndRunFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case "/repos/acme/app/git/ref/tags/v1.0":
			io.WriteString(w, `{"ref":"refs/tags/v1.0"}`)
		case "/repos/acme/app/git/ref/heads/feat/x%20y":
			io.WriteString(w, `{"ref":"refs/heads/feat/x y"}`)
		case "/repos/acme/app/actions/runs/5":
			io.WriteString(w, `{"event":"pull_request","head_branch":"feat","pull_requests":[{"number":7,"head":{"ref":"feat"}}],"repository":{"id":1},"workflow_id":42,"name":"run name"}`)
		case "/repos/acme/app/actions/workflows/42":
			io.WriteString(w, `{"id":42,"name":"CI","path":".github/workflows/ci.yml"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	tgt := Target{Owner: "acme", Repo: "app", InstallationID: 7}
	ctx := context.Background()
	for ref, want := range map[string]bool{"tags/v1.0": true, "heads/feat/x y": true, "tags/main": false} {
		if got, err := c.RefExists(ctx, tgt, ref); err != nil || got != want {
			t.Errorf("%s: %v %v", ref, got, err)
		}
	}
	run, err := c.WorkflowRun(ctx, tgt, 5)
	if err != nil || run.HeadBranch != "feat" || len(run.PullRequests) != 1 || run.PullRequests[0].Number != 7 || run.WorkflowID != 42 {
		t.Errorf("run %+v %v", run, err)
	}
	wf, err := c.Workflow(ctx, tgt, 42)
	if err != nil || wf.Name != "CI" || wf.Path != ".github/workflows/ci.yml" {
		t.Errorf("workflow %+v %v", wf, err)
	}
}

func TestOpenPullsByHeadAndForkHead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/app/actions/runs/6":
			io.WriteString(w, `{"event":"pull_request","head_branch":"feat","head_sha":"abc","pull_requests":[],"repository":{"id":1,"full_name":"acme/app"},"head_repository":{"id":2,"full_name":"mallory/app"}}`)
		case r.URL.Path == "/repos/acme/app/pulls" && r.URL.Query().Get("head") == "mallory:feat/x" && r.URL.Query().Get("state") == "open":
			io.WriteString(w, `[{"number":9,"state":"open","head":{"ref":"feat/x","sha":"abc","repo":{"id":2,"full_name":"mallory/app"}},"base":{"repo":{"id":1}}}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"message":"Not Found"}`)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	tgt := Target{Owner: "acme", Repo: "app", InstallationID: 7}
	ctx := context.Background()
	run, err := c.WorkflowRun(ctx, tgt, 6)
	if err != nil || run.HeadSHA != "abc" || !run.ForkHead() {
		t.Fatalf("run %+v %v", run, err)
	}
	same := RunInfo{HeadRepository: &RunRepo{ID: 1}, Repository: RunRepo{ID: 1}}
	if same.ForkHead() || (&RunInfo{Repository: RunRepo{ID: 1}}).ForkHead() {
		t.Fatal("ForkHead true for the same repository or no head repository")
	}
	pulls, err := c.OpenPullsByHead(ctx, tgt, "mallory", "feat/x")
	if err != nil || len(pulls) != 1 || pulls[0].Number != 9 || pulls[0].Head.SHA != "abc" || pulls[0].Head.Repo.ID != 2 || pulls[0].Base.Repo.ID != 1 {
		t.Fatalf("pulls %+v %v", pulls, err)
	}
}
