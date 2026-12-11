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

// fleetJobsServer has 1 queued run and 2 running runs in acme/web.
func fleetJobsServer(t *testing.T, runsTotal int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/web/actions/runs":
			ids := map[string][]int64{"queued": {11}, "in_progress": {12, 13}}[r.URL.Query().Get("status")]
			var runs []map[string]any
			for _, id := range ids {
				runs = append(runs, map[string]any{"id": id})
			}
			total := len(ids)
			if r.URL.Query().Get("status") == "in_progress" && runsTotal > 0 {
				total = runsTotal
			}
			json.NewEncoder(w).Encode(map[string]any{"total_count": total, "workflow_runs": runs})
		case "/repos/acme/web/actions/runs/11/jobs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 3, "jobs": []map[string]any{
				{"id": 1, "status": "queued", "labels": []string{"Linux-Small"}},
				{"id": 2, "status": "queued", "labels": []string{"linux-small"}},
				{"id": 3, "status": "queued", "labels": []string{"ubuntu-latest"}},
			}})
		case "/repos/acme/web/actions/runs/12/jobs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 3, "jobs": []map[string]any{
				{"id": 4, "status": "in_progress", "labels": []string{"linux-small"}},
				{"id": 5, "status": "completed", "labels": []string{"linux-small"}},
				{"id": 6, "status": "queued", "labels": []string{"linux-small"}},
			}})
		case "/repos/acme/web/actions/runs/13/jobs":
			json.NewEncoder(w).Encode(map[string]any{"total_count": 0, "jobs": []map[string]any{}})
		default:
			t.Errorf("unexpected %s", r.URL)
			w.WriteHeader(500)
		}
	}))
}

// FleetJobs counts the queued and the in-progress jobs with the label
// (no case) of the queued and the running workflow runs.
func TestFleetJobs(t *testing.T) {
	srv := fleetJobsServer(t, 0)
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	n, err := c.FleetJobs(context.Background(), Target{Owner: "acme", Repo: "web"}, "linux-small", 10)
	if err != nil {
		t.Fatal(err)
	}
	if n.Queued != 3 || n.Running != 1 || !n.Complete || n.Calls != 5 {
		t.Errorf("count %+v", n)
	}
}

// More runs than maxRuns: the count is not complete.
func TestFleetJobsIncomplete(t *testing.T) {
	srv := fleetJobsServer(t, 40)
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Tokens: StaticToken("tok")}
	n, err := c.FleetJobs(context.Background(), Target{Owner: "acme", Repo: "web"}, "linux-small", 10)
	if err != nil {
		t.Fatal(err)
	}
	if n.Complete {
		t.Errorf("count %+v: want not complete", n)
	}
}
