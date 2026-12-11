// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAttemptJobsPages(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path+"?"+r.URL.RawQuery)
		n := 100
		if r.URL.Query().Get("page") == "2" {
			n = 1
		}
		jobs := make([]string, n)
		for i := range jobs {
			jobs[i] = fmt.Sprintf(`{"id":%d,"status":"completed","conclusion":"failure","runner_name":"jobvm-1","completed_at":"2026-11-24T19:26:44Z"}`, i+1)
		}
		fmt.Fprintf(w, `{"total_count":101,"jobs":[%s]}`, strings.Join(jobs, ","))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	jobs, err := c.AttemptJobs(context.Background(), Target{Owner: "acme", Repo: "web"}, 45, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 101 || len(paths) != 2 || paths[0] != "/repos/acme/web/actions/runs/45/attempts/2/jobs?per_page=100&page=1" {
		t.Fatalf("jobs %d paths %v", len(jobs), paths)
	}
	if j := jobs[0]; j.Conclusion != "failure" || j.RunnerName != "jobvm-1" || j.CompletedAt.IsZero() {
		t.Errorf("job %+v", j)
	}
}

func TestAttemptJobsTooManyJobs(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		jobs := make([]string, 100)
		for i := range jobs {
			jobs[i] = fmt.Sprintf(`{"id":%d,"status":"completed","conclusion":"success"}`, i+1)
		}
		fmt.Fprintf(w, `{"total_count":1001,"jobs":[%s]}`, strings.Join(jobs, ","))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	jobs, err := c.AttemptJobs(context.Background(), Target{Owner: "acme", Repo: "web"}, 45, 1)
	if !errors.Is(err, ErrTooManyJobs) || jobs != nil {
		t.Fatalf("jobs %d err %v; want ErrTooManyJobs and no jobs", len(jobs), err)
	}
	if calls != maxAttemptPages {
		t.Errorf("calls %d; want %d", calls, maxAttemptPages)
	}
}

func TestRerunFailedJobs(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Method + " " + r.URL.Path
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	if err := c.RerunFailedJobs(context.Background(), Target{Owner: "acme", Repo: "web"}, 45); err != nil {
		t.Fatal(err)
	}
	if got != "POST /repos/acme/web/actions/runs/45/rerun-failed-jobs" {
		t.Errorf("request %s", got)
	}
}
