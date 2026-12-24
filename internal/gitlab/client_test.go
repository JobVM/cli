// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlab_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/internal/gitlab/gitlabtest"
	"github.com/jobvm/cli/provider"
)

// A redirect to another host must not get the API token: Go keeps a
// custom header such as PRIVATE-TOKEN on a redirect to any host.
func TestRedirectToOtherHostKeepsToken(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != "" {
			leaked.Store(true)
		}
		w.Write([]byte(`{"version":"19.1.0"}`))
	}))
	defer other.Close()
	gl := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v4/version":
			http.Redirect(w, r, other.URL+"/api/v4/version", http.StatusFound)
		case "/api/v4/projects/1":
			http.Redirect(w, r, "/api/v4/projects/2", http.StatusMovedPermanently)
		case "/api/v4/projects/2":
			if r.Header.Get("PRIVATE-TOKEN") != "glpat-secret" {
				http.Error(w, `{"message":"401 Unauthorized"}`, http.StatusUnauthorized)
				return
			}
			w.Write([]byte(`{"id":2,"path_with_namespace":"acme/web"}`))
		}
	}))
	defer gl.Close()
	for _, hc := range []*http.Client{nil, gl.Client()} {
		c := &gitlab.Client{BaseURL: gl.URL, Token: "glpat-secret", HTTP: hc}
		if _, err := c.Version(context.Background()); err == nil {
			t.Error("a redirect to another host: no error")
		}
		if leaked.Load() {
			t.Fatal("the other host got the API token")
		}
		// A redirect on the same host still works, with the token.
		p, err := c.Project(context.Background(), "1")
		if err != nil || p.ID != 2 {
			t.Errorf("a redirect on the same host: %+v, %v", p, err)
		}
	}
}

// Each list reads all pages when the answer has only the Link header
// (https://docs.gitlab.com/api/rest/, "Pagination").
func TestListsFollowTheLinkHeader(t *testing.T) {
	for _, linkOnly := range []bool{false, true} {
		fake := gitlabtest.New()
		defer fake.Close()
		fake.LinkOnly, fake.PerPage = linkOnly, 2
		fake.Groups["acme"] = 7
		for i := range int64(5) {
			fake.Projects[fmt.Sprintf("acme/p%d", i)] = 380 + i
			fake.Jobs[10+i] = &gitlabtest.Job{ID: 10 + i, ProjectID: 380, Status: "pending"}
			fake.Runners[20+i] = &gitlabtest.Runner{ID: 20 + i, Type: "project_type", OwnerID: 380, Description: fmt.Sprint("jobvm-", i)}
		}
		c := &gitlab.Client{BaseURL: fake.URL()}
		jobs, more, err := c.PendingJobs(t.Context(), "380", 3)
		if len(jobs) != 5 || more || err != nil {
			t.Errorf("link only %v: %d jobs, more %v, %v", linkOnly, len(jobs), more, err)
		}
		if _, more, _ = c.PendingJobs(t.Context(), "380", 2); !more {
			t.Errorf("link only %v: 2 of 3 pages and more is false", linkOnly)
		}
		if ps, more, err := c.GroupProjects(t.Context(), "acme", 150); len(ps) != 5 || more || err != nil {
			t.Errorf("link only %v: %d projects, more %v, %v", linkOnly, len(ps), more, err)
		}
		if rs, err := c.Runners(t.Context(), gitlab.ProjectRunner, "380"); len(rs) != 5 || err != nil {
			t.Errorf("link only %v: %d runners, %v", linkOnly, len(rs), err)
		}
		if rs, more, err := c.OwnRunners(t.Context(), gitlab.ProjectRunner); len(rs) != 5 || more || err != nil {
			t.Errorf("link only %v: %d own runners, more %v, %v", linkOnly, len(rs), more, err)
		}
	}
}

// A runner list over the page limit is an error. With a short list, the
// adapter makes a second runner for a name that it does not see.
func TestLongRunnerListMakesNoSecondRunner(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.PerPage = 1
	fake.Projects["acme/web"] = 380
	for i := range int64(11) {
		fake.Runners[20+i] = &gitlabtest.Runner{ID: 20 + i, Type: "project_type", OwnerID: 380, Description: fmt.Sprint("other-", i)}
	}
	fake.Runners[30].Description = "jobvm-x"
	f := &gitlab.Forge{Client: &gitlab.Client{BaseURL: fake.URL()}}
	_, err := f.RunnerCredential(t.Context(), provider.CredentialRequest{Name: "jobvm-x", Labels: []string{"jobvm/cpu=2"},
		Target: provider.ForgeTarget{Owner: "acme", Repo: "web"}})
	if n := fake.Count("POST /user/runners"); err == nil || n != 0 {
		t.Errorf("error %v, %d runner creates; want an error and no create", err, n)
	}
}

// A 429 answer keeps the wait time of GitLab
// (https://docs.gitlab.com/user/gitlab_com/rate_limits/).
func TestRateLimitError(t *testing.T) {
	fake := gitlabtest.New()
	defer fake.Close()
	fake.Projects["acme/web"] = 380
	fake.Limits = map[string]int{"GET /projects/:id": 0}
	_, err := (&gitlab.Client{BaseURL: fake.URL()}).Project(t.Context(), "380")
	var ae *gitlab.APIError
	if !gitlab.IsRateLimited(err) || !errors.As(err, &ae) || ae.RetryAfter != time.Minute {
		t.Errorf("error %#v, want 429 with 1 minute", err)
	}
	if gitlab.IsNotFound(err) || gitlab.IsForbidden(err) || gitlab.IsRateLimited(&gitlab.APIError{Status: 503}) {
		t.Error("a 429 answer must not match another status")
	}
}

// The connection ends in the middle of a raw file: an error, not a short
// file.
func TestCutAnswerIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("build:\n"))
	}))
	defer srv.Close()
	if b, err := (&gitlab.Client{BaseURL: srv.URL}).RawFile(t.Context(), "380", ".gitlab-ci.yml", "main"); err == nil {
		t.Errorf("a cut answer gives %q and no error", b)
	}
}

// A next link without a page number (a keyset link) is an error, not the
// end of the list: with a short runner list, the adapter makes a second
// runner.
func TestNextLinkWithoutPageIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", `<https://gitlab.example.com/api/v4/list?cursor=abc&per_page=100>; rel="next"`)
		w.Write([]byte("[]"))
	}))
	defer srv.Close()
	c := &gitlab.Client{BaseURL: srv.URL}
	if _, _, err := c.PendingJobs(t.Context(), "380", 3); err == nil {
		t.Error("jobs: no error")
	}
	if _, _, err := c.GroupProjects(t.Context(), "acme", 150); err == nil {
		t.Error("projects: no error")
	}
	if _, err := c.Runners(t.Context(), gitlab.ProjectRunner, "380"); err == nil {
		t.Error("runners: no error")
	}
	if _, _, err := c.OwnRunners(t.Context(), gitlab.ProjectRunner); err == nil {
		t.Error("own runners: no error")
	}
}
