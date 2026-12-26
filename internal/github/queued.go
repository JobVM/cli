// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/jobvm/cli/internal/pages"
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

// QueuedQuery tells QueuedJobs what to read.
type QueuedQuery struct {
	// MaxRuns is the most runs of each status that the read looks at.
	// It is also the page size of the run lists. 0: 5.
	MaxRuns int
	// QueuedPage and RunningPage are the pages of the two run lists (0
	// or 1: the newest runs). QueuedRead has the pages for the next read.
	QueuedPage, RunningPage int
	// StartedBefore: skip a run whose latest attempt started after this
	// time. Its jobs are not older than the attempt. Zero: no filter.
	StartedBefore time.Time
	// ExtraPages is the most job pages after the first page of each run
	// (a run with more than 100 jobs), for all runs together.
	ExtraPages int
	// ExtraStart selects the first of the extra job pages of all runs
	// (modulo their number). A caller that adds ExtraPages after each read
	// gets all pages in turn. 0: the first page.
	ExtraStart int
}

// MaxCalls is the most API calls of a read with the query q.
func (q QueuedQuery) MaxCalls() int { return 2 + 2*q.maxRuns() + max(q.ExtraPages, 0) }

func (q QueuedQuery) maxRuns() int {
	if q.MaxRuns <= 0 {
		return 5
	}
	return min(q.MaxRuns, 100) // the largest page
}

// QueuedRead is the result of QueuedJobs. Calls is right also with an
// error.
type QueuedRead struct {
	Jobs                    []QueuedJob
	Calls                   int
	NextQueued, NextRunning int // the pages of the next read
	// ExtraLeft is the number of job pages that this read did not get
	// (more extra pages than ExtraPages).
	ExtraLeft int
}

// maxSearchRuns is the most runs that GitHub returns for a list with a
// status filter (REST reference, "List workflow runs for a repository").
const maxSearchRuns = 1000

// QueuedJobs lists the queued jobs of the workflow runs of a repository
// that are "queued" or "in_progress" (a run with a running job can have
// queued jobs, for example a matrix). It reads one page of the runs of
// each status, and the latest attempt of each run. A caller that gives
// the next pages back reads all runs in turn. API calls: 2, plus 1 for
// each run that the filter keeps, plus the extra job pages.
func (c *Client) QueuedJobs(ctx context.Context, t Target, q QueuedQuery) (QueuedRead, error) {
	n := q.maxRuns()
	repo := "/repos/" + url.PathEscape(t.Owner) + "/" + url.PathEscape(t.Repo)
	res := QueuedRead{NextQueued: q.QueuedPage, NextRunning: q.RunningPage}
	var runs []int64
	for _, l := range []struct {
		status string
		next   *int
	}{{"queued", &res.NextQueued}, {"in_progress", &res.NextRunning}} {
		var out struct {
			Total int `json:"total_count"`
			Runs  []struct {
				ID        int64     `json:"id"`
				StartedAt time.Time `json:"run_started_at"`
			} `json:"workflow_runs"`
		}
		page := max(*l.next, 1)
		res.Calls++
		path := fmt.Sprintf("%s/actions/runs?status=%s&per_page=%d&page=%d", repo, l.status, n, page)
		if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
			return res, err
		}
		*l.next = 1
		if len(out.Runs) > 0 && page*n < min(out.Total, maxSearchRuns) {
			*l.next = page + 1
		}
		for i, r := range out.Runs {
			if i < n && (q.StartedBefore.IsZero() || !r.StartedAt.After(q.StartedBefore)) {
				runs = append(runs, r.ID)
			}
		}
	}
	read := func(id int64, page int) (total int, err error) {
		var out struct {
			Total int         `json:"total_count"`
			Jobs  []QueuedJob `json:"jobs"`
		}
		res.Calls++
		path := fmt.Sprintf("%s/actions/runs/%d/jobs?filter=latest&per_page=100&page=%d", repo, id, page)
		if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
			return 0, err
		}
		for _, j := range out.Jobs {
			if j.Status == "queued" {
				res.Jobs = append(res.Jobs, j)
			}
		}
		if len(out.Jobs) == 0 {
			return 0, nil
		}
		return out.Total, nil
	}
	// The first page of each run, then the other pages.
	type jobPage struct {
		run  int64
		page int
	}
	var extra []jobPage
	for _, id := range runs {
		total, err := read(id, 1)
		if err != nil {
			return res, err
		}
		for page := 2; (page-1)*100 < total; page++ {
			extra = append(extra, jobPage{id, page})
		}
	}
	n = min(max(q.ExtraPages, 0), len(extra))
	res.ExtraLeft = len(extra) - n
	for i := range n {
		p := extra[(max(q.ExtraStart, 0)+i)%len(extra)]
		if _, err := read(p.run, p.page); err != nil {
			return res, err
		}
	}
	return res, nil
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
const runJobPages = 10

// RunnerJob returns the job of a workflow run that ran on the runner
// with this name, or nil when no job of the run has this runner. It reads
// all attempts of the run. When the run has more jobs than runJobPages
// pages and the job is not in them, the error wraps pages.ErrIncomplete.
// The scale set intake uses it for the queue
// time: a scale set message can come without one (Pitlane #62).
func (c *Client) RunnerJob(ctx context.Context, t Target, runID int64, runner string) (*RunJob, error) {
	repo := "/repos/" + url.PathEscape(t.Owner) + "/" + url.PathEscape(t.Repo)
	for page := 1; page <= runJobPages; page++ {
		var out struct {
			Total int      `json:"total_count"`
			Jobs  []RunJob `json:"jobs"`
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
		if len(out.Jobs) < 100 || out.Total > 0 && page*100 >= out.Total {
			return nil, nil
		}
	}
	return nil, fmt.Errorf("%w: run %d has more than %d jobs", pages.ErrIncomplete, runID, runJobPages*100)
}
