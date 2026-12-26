// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/pages"
)

func TestQueuedJobs(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		switch r.URL.Path {
		case "/repos/acme/web/actions/runs":
			if r.URL.Query().Get("per_page") != "2" {
				t.Errorf("per_page %q", r.URL.Query().Get("per_page"))
			}
			ids := map[string][]int64{"queued": {11}, "in_progress": {12, 13, 14}}[r.URL.Query().Get("status")]
			var runs []map[string]any
			for _, id := range ids {
				runs = append(runs, map[string]any{"id": id})
			}
			json.NewEncoder(w).Encode(map[string]any{"workflow_runs": runs})
		case "/repos/acme/web/actions/runs/11/jobs":
			if r.URL.Query().Get("filter") != "latest" {
				t.Errorf("filter %q", r.URL.Query().Get("filter"))
			}
			json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{
				{"id": 1, "run_id": 11, "status": "queued", "labels": []string{"jobvm/cpu=2"}, "created_at": "2026-11-22T21:57:32Z"},
			}})
		case "/repos/acme/web/actions/runs/12/jobs":
			json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{
				{"id": 2, "run_id": 12, "status": "in_progress"},
				{"id": 3, "run_id": 12, "status": "queued", "labels": []string{"ubuntu-latest"}},
			}})
		case "/repos/acme/web/actions/runs/13/jobs":
			json.NewEncoder(w).Encode(map[string]any{"jobs": []map[string]any{}})
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	res, err := c.QueuedJobs(context.Background(), Target{Owner: "acme", Repo: "web", InstallationID: 7}, QueuedQuery{MaxRuns: 2})
	if err != nil {
		t.Fatal(err)
	}
	jobs, calls := res.Jobs, res.Calls
	// Run 14 is not read: maxRuns of each status.
	if calls != 5 || len(paths) != 5 {
		t.Fatalf("calls %d, paths %v", calls, paths)
	}
	if len(jobs) != 2 || jobs[0].ID != 1 || jobs[1].ID != 3 || jobs[0].Labels[0] != "jobvm/cpu=2" || jobs[0].CreatedAt.IsZero() {
		t.Fatalf("jobs %+v", jobs)
	}
}

// TestQueuedJobsPages: the read goes through the pages of the run lists,
// skips a young run, and reads the other job pages of a long run in its
// limit.
func TestQueuedJobsPages(t *testing.T) {
	old, young := "2026-11-22T21:00:00Z", "2026-11-22T21:58:00Z"
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path+"#"+r.URL.Query().Get("page"))
		q := r.URL.Query()
		run := func(id int, at string) map[string]any { return map[string]any{"id": id, "run_started_at": at} }
		switch {
		case r.URL.Path == "/repos/acme/web/actions/runs" && q.Get("status") == "queued":
			runs := map[string][]map[string]any{"1": {run(1, young), run(2, old)}, "2": {run(3, old)}}[q.Get("page")]
			json.NewEncoder(w).Encode(map[string]any{"total_count": 3, "workflow_runs": runs})
		case r.URL.Path == "/repos/acme/web/actions/runs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "workflow_runs": []any{}})
		case r.URL.Path == "/repos/acme/web/actions/runs/2/jobs":
			var id int64
			fmt.Sscan(q.Get("page"), &id)
			json.NewEncoder(w).Encode(map[string]any{"total_count": 450, "jobs": []map[string]any{{"id": id, "status": "queued"}}})
		default:
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "jobs": []map[string]any{{"id": 30, "status": "queued"}}})
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	before, _ := time.Parse(time.RFC3339, "2026-11-22T21:55:00Z")
	q := QueuedQuery{MaxRuns: 2, StartedBefore: before, ExtraPages: 3}
	res, err := c.QueuedJobs(context.Background(), Target{Owner: "acme", Repo: "web"}, q)
	if err != nil {
		t.Fatal(err)
	}
	// Two lists, page 1 of run 2 and 3 of its 4 other pages. Not run 1.
	if res.Calls != 6 || len(paths) != 6 || len(res.Jobs) != 4 || res.Calls > q.MaxCalls() {
		t.Fatalf("calls %d, jobs %d, paths %v", res.Calls, len(res.Jobs), paths)
	}
	if res.NextQueued != 2 || res.NextRunning != 1 {
		t.Fatalf("next pages %d and %d, want 2 and 1", res.NextQueued, res.NextRunning)
	}
	q.QueuedPage, q.RunningPage = res.NextQueued, res.NextRunning
	res, err = c.QueuedJobs(context.Background(), Target{Owner: "acme", Repo: "web"}, q)
	if err != nil || len(res.Jobs) != 1 || res.Jobs[0].ID != 30 || res.NextQueued != 1 {
		t.Fatalf("second page: %+v %v", res, err)
	}
}

// TestRunnerJob: the scale set intake finds the job of a runner in its
// workflow run, for the queue time (created_at) that a scale set message
// can leave out (Pitlane #62).
func TestRunnerJob(t *testing.T) {
	var pages []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/web/actions/runs/9/jobs" {
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(500)
			return
		}
		if r.URL.Query().Get("filter") != "all" {
			t.Errorf("filter %q", r.URL.Query().Get("filter"))
		}
		page := r.URL.Query().Get("page")
		pages = append(pages, page)
		var jobs []map[string]any
		if page == "1" {
			for i := range 100 {
				jobs = append(jobs, map[string]any{"id": i + 1, "runner_name": "other"})
			}
		} else {
			jobs = append(jobs, map[string]any{"id": 501, "name": "build", "runner_name": "jobvm-s5-11", "status": "completed",
				"created_at": "2026-11-22T21:57:32Z", "started_at": "2026-11-22T21:57:50Z"})
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": 101, "jobs": jobs})
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	tgt := Target{Owner: "acme", Repo: "web"}
	j, err := c.RunnerJob(context.Background(), tgt, 9, "jobvm-s5-11")
	if err != nil {
		t.Fatal(err)
	}
	if j == nil || j.ID != 501 || j.CreatedAt.IsZero() || j.StartedAt.Sub(j.CreatedAt).Seconds() != 18 {
		t.Fatalf("job %+v", j)
	}
	if len(pages) != 2 {
		t.Errorf("pages %v", pages)
	}
	j, err = c.RunnerJob(context.Background(), tgt, 9, "jobvm-s5-99")
	if err != nil || j != nil {
		t.Errorf("unknown runner: %+v %v", j, err)
	}
}

// TestRunnerJobTooMany: the job can be after the last page that RunnerJob
// reads. That is an error, not "no job". A job on page 6 is found.
func TestRunnerJobTooMany(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		jobs := make([]map[string]any, 100)
		for i := range jobs {
			jobs[i] = map[string]any{"id": i + 1, "runner_name": "other"}
		}
		if r.URL.Query().Get("page") == "6" {
			jobs[7]["runner_name"] = "jobvm-page6"
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": 5000, "jobs": jobs})
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	tgt := Target{Owner: "acme", Repo: "web"}
	if j, err := c.RunnerJob(context.Background(), tgt, 9, "jobvm-page6"); err != nil || j == nil {
		t.Errorf("page 6: %+v %v", j, err)
	}
	calls = 0
	if j, err := c.RunnerJob(context.Background(), tgt, 9, "jobvm-late"); !errors.Is(err, pages.ErrIncomplete) || j != nil || calls != runJobPages {
		t.Errorf("after the limit: %+v %v in %d calls", j, err, calls)
	}
}

// TestQueuedJobsExtraStart: a run with more job pages than one read gets.
// The reads with other starts get all pages, with the same number of
// calls, and each read tells how many pages it did not get.
func TestQueuedJobsExtraStart(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			id, _ := strconv.Atoi(q.Get("page"))
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1000, "jobs": []map[string]any{{"id": id, "status": "queued"}}})
		case q.Get("status") == "queued":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 1, "workflow_runs": []map[string]any{{"id": 2}}})
		default:
			json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "workflow_runs": []any{}})
		}
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	seen := map[int64]bool{}
	for start := range 9 {
		res, err := c.QueuedJobs(context.Background(), Target{Owner: "acme", Repo: "web"}, QueuedQuery{MaxRuns: 5, ExtraPages: 4, ExtraStart: start + 9000})
		if err != nil {
			t.Fatal(err)
		}
		if res.Calls != 7 || res.ExtraLeft != 5 {
			t.Errorf("start %d: %d calls, %d pages left; want 7 and 5", start, res.Calls, res.ExtraLeft)
		}
		for _, j := range res.Jobs {
			seen[j.ID] = true
		}
	}
	if len(seen) != 10 {
		t.Errorf("pages %v; want all 10", seen)
	}
}
