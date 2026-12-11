// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// FleetJobCount is the count of the jobs with one runs-on label in one
// repository (FleetJobs).
type FleetJobCount struct {
	Queued  int // jobs with the status "queued"
	Running int // jobs with the status "in_progress"
	// Complete is false when GitHub has more runs or more jobs than the
	// calls read. The count is then too low, and the caller must not use
	// it as a limit.
	Complete bool
	Calls    int // the API calls
}

// FleetJobs counts the queued and the in-progress jobs with the label
// (case-insensitive) in the queued and the in-progress workflow runs of
// the repository. It reads at most maxRuns runs of each status, and the
// latest attempt of each run. API calls: 2, plus 1 for each run. The scale
// set listener uses it to cap TotalAssignedJobs (G2,
// internal/scaleset/assigned.go).
func (c *Client) FleetJobs(ctx context.Context, t Target, label string, maxRuns int) (FleetJobCount, error) {
	if maxRuns <= 0 {
		maxRuns = 20
	}
	n := FleetJobCount{Complete: true}
	repo := "/repos/" + url.PathEscape(t.Owner) + "/" + url.PathEscape(t.Repo)
	var runs []int64
	for _, st := range []string{"queued", "in_progress"} {
		var out struct {
			Total int `json:"total_count"`
			Runs  []struct {
				ID int64 `json:"id"`
			} `json:"workflow_runs"`
		}
		n.Calls++
		path := fmt.Sprintf("%s/actions/runs?status=%s&per_page=%d", repo, st, maxRuns)
		if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
			return n, err
		}
		if out.Total > len(out.Runs) || len(out.Runs) > maxRuns {
			n.Complete = false
			return n, nil
		}
		for _, r := range out.Runs {
			runs = append(runs, r.ID)
		}
	}
	for _, id := range runs {
		var out struct {
			Total int `json:"total_count"`
			Jobs  []struct {
				Status string   `json:"status"`
				Labels []string `json:"labels"`
			} `json:"jobs"`
		}
		n.Calls++
		path := fmt.Sprintf("%s/actions/runs/%d/jobs?filter=latest&per_page=100", repo, id)
		if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
			return n, err
		}
		if out.Total > len(out.Jobs) {
			n.Complete = false
		}
		for _, j := range out.Jobs {
			if !hasLabel(j.Labels, label) {
				continue
			}
			switch j.Status {
			case "queued":
				n.Queued++
			case "in_progress":
				n.Running++
			}
		}
	}
	return n, nil
}

func hasLabel(ls []string, label string) bool {
	for _, l := range ls {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}
