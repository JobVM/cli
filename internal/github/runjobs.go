// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// RunJobSteps is one job of a workflow run with its steps (the optimizer
// step rules, internal/optimize).
type RunJobSteps struct {
	ID    int64     `json:"id"`
	Steps []JobStep `json:"steps"`
}

// RunJobsPageSize is the jobs of one page of RunJobsPage (the most that
// GitHub gives).
const RunJobsPageSize = 100

// RunJobsPage returns one page (1, 2, ...) of the jobs of a workflow run,
// of all attempts, with their steps. One call gives the steps of up to
// RunJobsPageSize jobs; Job gives the steps of one job. total is the
// count of jobs of the run.
func (c *Client) RunJobsPage(ctx context.Context, t Target, runID int64, page int) (jobs []RunJobSteps, total int, err error) {
	var out struct {
		Total int           `json:"total_count"`
		Jobs  []RunJobSteps `json:"jobs"`
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/jobs?filter=all&per_page=%d&page=%d",
		url.PathEscape(t.Owner), url.PathEscape(t.Repo), runID, RunJobsPageSize, page)
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return nil, 0, err
	}
	return out.Jobs, out.Total, nil
}
