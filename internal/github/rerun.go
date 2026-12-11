// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// AttemptJob is one job of a workflow run attempt.
type AttemptJob struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Status     string `json:"status"`     // queued, in_progress, completed, ...
	Conclusion string `json:"conclusion"` // success, failure, cancelled, skipped, ...
	RunnerName string `json:"runner_name"`
	// CompletedAt is zero for a job that did not end.
	CompletedAt time.Time `json:"completed_at"`
}

// maxAttemptPages limits AttemptJobs to 1,000 jobs (10 pages of 100).
const maxAttemptPages = 10

// ErrTooManyJobs is the error of AttemptJobs for an attempt with more than
// maxAttemptPages * 100 jobs. A caller that decides from the jobs (for
// example, a re-run) must not decide from a part of them.
var ErrTooManyJobs = errors.New("github: the run attempt has more jobs than the controller reads")

// AttemptJobs returns the jobs of one attempt of a workflow run. It makes
// one call for each 100 jobs. When the attempt has more jobs than
// maxAttemptPages * 100, it returns ErrTooManyJobs (not a part of the jobs).
func (c *Client) AttemptJobs(ctx context.Context, t Target, runID int64, attempt int) ([]AttemptJob, error) {
	var all []AttemptJob
	total := 0
	for page := 1; page <= maxAttemptPages; page++ {
		var out struct {
			Total int          `json:"total_count"`
			Jobs  []AttemptJob `json:"jobs"`
		}
		path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/attempts/%d/jobs?per_page=100&page=%d",
			url.PathEscape(t.Owner), url.PathEscape(t.Repo), runID, attempt, page)
		if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Jobs...)
		total = out.Total
		if len(out.Jobs) < 100 || len(all) >= out.Total {
			break
		}
	}
	if len(all) < total {
		return nil, fmt.Errorf("%w: run %d attempt %d has %d jobs", ErrTooManyJobs, runID, attempt, total)
	}
	return all, nil
}

// RerunFailedJobs starts a new attempt of a workflow run with all its
// failed jobs and their dependent jobs (needs "actions: write").
func (c *Client) RerunFailedJobs(ctx context.Context, t Target, runID int64) error {
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/rerun-failed-jobs", url.PathEscape(t.Owner), url.PathEscape(t.Repo), runID)
	return c.do(ctx, t.InstallationID, http.MethodPost, path, map[string]any{}, nil)
}
