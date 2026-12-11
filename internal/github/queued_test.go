// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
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
	jobs, calls, err := c.QueuedJobs(context.Background(), Target{Owner: "acme", Repo: "web", InstallationID: 7}, 2)
	if err != nil {
		t.Fatal(err)
	}
	// Run 14 is not read: maxRuns of each status.
	if calls != 5 || len(paths) != 5 {
		t.Fatalf("calls %d, paths %v", calls, paths)
	}
	if len(jobs) != 2 || jobs[0].ID != 1 || jobs[1].ID != 3 || jobs[0].Labels[0] != "jobvm/cpu=2" || jobs[0].CreatedAt.IsZero() {
		t.Fatalf("jobs %+v", jobs)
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
