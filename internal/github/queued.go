// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// QueuedJob is a workflow job that waits for a runner (status "queued").
type QueuedJob struct {
	ID           int64     `json:"id"`
	RunID        int64     `json:"run_id"`
	RunAttempt   int       `json:"run_attempt"`
	Status       string    `json:"status"`
	Name         string    `json:"name"`
	WorkflowName string    `json:"workflow_name"`
	Labels       []string  `json:"labels"`
	HeadSHA      string    `json:"head_sha"`
	HeadBranch   string    `json:"head_branch"`
	HTMLURL      string    `json:"html_url"`
	CreatedAt    time.Time `json:"created_at"`
}

// QueuedJobs lists the queued jobs of the workflow runs of a repository
// that are "queued" or "in_progress" (a run with a running job can have
// queued jobs, for example a matrix). It reads at most maxRuns runs of
// each status, and the latest attempt of each run. API calls: 2, plus 1
// for each run. It returns the number of calls with the jobs.
func (c *Client) QueuedJobs(ctx context.Context, t Target, maxRuns int) ([]QueuedJob, int, error) {
	if maxRuns <= 0 {
		maxRuns = 5
	}
	repo := "/repos/" + url.PathEscape(t.Owner) + "/" + url.PathEscape(t.Repo)
	calls := 0
	var runs []int64
	for _, st := range []string{"queued", "in_progress"} {
		var out struct {
			Runs []struct {
				ID int64 `json:"id"`
			} `json:"workflow_runs"`
		}
		calls++
		path := fmt.Sprintf("%s/actions/runs?status=%s&per_page=%d", repo, st, maxRuns)
		if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
			return nil, calls, err
		}
		for i, r := range out.Runs {
			if i < maxRuns {
				runs = append(runs, r.ID)
			}
		}
	}
	var jobs []QueuedJob
	for _, id := range runs {
		var out struct {
			Jobs []QueuedJob `json:"jobs"`
		}
		calls++
		path := fmt.Sprintf("%s/actions/runs/%d/jobs?filter=latest&per_page=100", repo, id)
		if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
			return jobs, calls, err
		}
		for _, j := range out.Jobs {
			if j.Status == "queued" {
				jobs = append(jobs, j)
			}
		}
	}
	return jobs, calls, nil
}

// RunJob is a job of a workflow run, with the GitHub times.
type RunJob struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	RunnerName string    `json:"runner_name"`
	CreatedAt  time.Time `json:"created_at"`
	StartedAt  time.Time `json:"started_at"`
}

// runJobPages is the most pages that RunnerJob reads (100 jobs each).
const runJobPages = 5

// RunnerJob returns the job of a workflow run that ran on the runner
// with this name, or nil when no job of the run has this runner. It reads
// all attempts of the run. The scale set intake uses it for the queue
// time: a scale set message can come without one (Pitlane #62).
func (c *Client) RunnerJob(ctx context.Context, t Target, runID int64, runner string) (*RunJob, error) {
	repo := "/repos/" + url.PathEscape(t.Owner) + "/" + url.PathEscape(t.Repo)
	for page := 1; page <= runJobPages; page++ {
		var out struct {
			Jobs []RunJob `json:"jobs"`
		}
		path := fmt.Sprintf("%s/actions/runs/%d/jobs?filter=all&per_page=100&page=%d", repo, runID, page)
		if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
			return nil, err
		}
		for i := range out.Jobs {
			if out.Jobs[i].RunnerName == runner {
				return &out.Jobs[i], nil
			}
		}
		if len(out.Jobs) < 100 {
			break
		}
	}
	return nil, nil
}
