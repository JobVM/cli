// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jobvm/cli/provider"
)

// Post calls POST path with a JSON body. It is used only by the opt-in
// run test (workflow_dispatch). The answer body is ignored.
func (g *GH) Post(ctx context.Context, token, path string, in any) error {
	_, _, err := g.do(ctx, http.MethodPost, token, path, in, 1<<20)
	return err
}

// RunTest dispatches one existing workflow with workflow_dispatch and
// follows its jobs until each job has started. It pushes nothing. The
// workflow must have an "on: workflow_dispatch" trigger.
type RunTest struct {
	GH       *GH
	Token    string // the operator's token; needs actions:write (repo scope)
	Repo     string // owner/name
	Workflow string // file name (smoke.yml) or workflow ID
	Ref      string // branch or tag; empty: the default branch
	Timeout  time.Duration
	Poll     time.Duration
	Now      func() time.Time
	Sleep    func(context.Context, time.Duration) error
}

func (t *RunTest) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

func (t *RunTest) sleep(ctx context.Context, d time.Duration) error {
	if t.Sleep != nil {
		return t.Sleep(ctx, d)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// Check returns the gh.run-test check (stage first-job).
func (t *RunTest) Check() provider.Check {
	return provider.Check{ID: "gh.run-test", Title: "A dispatched workflow starts on JobVM", Run: t.run}
}

type wfRun struct {
	ID        int64     `json:"id"`
	Status    string    `json:"status"`
	HTMLURL   string    `json:"html_url"`
	CreatedAt time.Time `json:"created_at"`
	Event     string    `json:"event"`
}

func (t *RunTest) run(ctx context.Context) provider.Result {
	if t.Token == "" {
		return skip("no GitHub token (GITHUB_TOKEN or gh auth login)")
	}
	if t.Workflow == "" {
		return fail("run jobvm doctor --stage first-job --workflow FILE, for example --workflow smoke.yml", "no workflow to dispatch")
	}
	poll := t.Poll
	if poll <= 0 {
		poll = 5 * time.Second
	}
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	rp, err := repoAPIPath(t.Repo)
	if err != nil {
		return fail("pass --repo OWNER/REPO to jobvm doctor --stage first-job", "%v", err)
	}
	ref := t.Ref
	if ref == "" {
		var repo struct {
			DefaultBranch string `json:"default_branch"`
		}
		if _, err := t.GH.Get(ctx, t.Token, "/repos/"+rp, &repo); err != nil {
			return fail("check the repository name; run jobvm doctor --stage github for the token scope", "read %s: %v", t.Repo, err)
		}
		ref = repo.DefaultBranch
	}
	wf := url.PathEscape(t.Workflow)
	start := t.now().Add(-5 * time.Second)
	if err := t.GH.Post(ctx, t.Token, "/repos/"+rp+"/actions/workflows/"+wf+"/dispatches", map[string]string{"ref": ref}); err != nil {
		return fail("the workflow needs `on: workflow_dispatch`, and the token needs the repo (or actions:write) scope",
			"dispatch %s on %s@%s: %v", t.Workflow, t.Repo, ref, err)
	}
	deadline := t.now().Add(timeout)
	var run *wfRun
	for run == nil {
		var out struct {
			Runs []wfRun `json:"workflow_runs"`
		}
		path := "/repos/" + rp + "/actions/workflows/" + wf + "/runs?event=workflow_dispatch&per_page=10"
		if _, err := t.GH.Get(ctx, t.Token, path, &out); err != nil {
			return fail("check the token with jobvm doctor --stage github, then run the test again", "list runs: %v", err)
		}
		for i := range out.Runs {
			if !out.Runs[i].CreatedAt.Before(start) {
				r := out.Runs[i]
				run = &r
				break
			}
		}
		if run != nil {
			break
		}
		if t.now().After(deadline) {
			return fail("check the Actions tab of "+t.Repo, "no run appeared in %s", Short(timeout))
		}
		if err := t.sleep(ctx, poll); err != nil {
			return fail("run jobvm doctor --stage first-job again", "wait for the run: %v", err)
		}
	}
	for {
		var out struct {
			Jobs []Job `json:"jobs"`
		}
		if _, err := t.GH.Get(ctx, t.Token, fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?per_page=100", rp, run.ID), &out); err != nil {
			return fail("check the token with jobvm doctor --stage github, then run the test again", "list jobs of run %d: %v", run.ID, err)
		}
		var mine []Job
		for _, j := range out.Jobs {
			if j.IsJobVM() {
				mine = append(mine, j)
			}
		}
		waiting := 0
		for _, j := range mine {
			if j.Status == "queued" || j.StartedAt.IsZero() {
				waiting++
			}
		}
		if len(out.Jobs) > 0 && len(mine) == 0 {
			return fail(docsurl.Links("set runs-on: jobvm/... in the workflow file (docs/ai/README.md)"), "run %d has no jobvm job", run.ID)
		}
		if len(mine) > 0 && waiting == 0 {
			r := pass("run %d: %d jobvm jobs started", run.ID, len(mine))
			var worst time.Duration
			for _, j := range mine {
				d := j.StartedAt.Sub(j.CreatedAt)
				worst = max(worst, d)
				r.Details = append(r.Details, fmt.Sprintf("job %d %s: queue to start %s (%s)", j.ID, Trunc(j.Name, 30), Short(d), strings.Join(j.Labels, " ")))
			}
			r.Details = append(r.Details, run.HTMLURL)
			if worst > 3*time.Minute {
				r.Status = provider.Warn
				r.Reason = fmt.Sprintf("run %d: jobs started, slowest after %s", run.ID, Short(worst))
				r.Fix = "jobvm logs --project PROJECT JOB_ID; check GCE create time and NAT ports"
			}
			return r
		}
		if t.now().After(deadline) {
			r := fail("jobvm logs --project PROJECT JOB_ID; jobvm doctor --stage deployed", "run %d: %d of %d jobvm jobs still queued after %s", run.ID, waiting, len(mine), Short(timeout))
			for _, j := range mine {
				if j.StartedAt.IsZero() {
					r.Details = append(r.Details, fmt.Sprintf("job %d queued: %s", j.ID, strings.Join(j.Labels, " ")))
				}
			}
			return r
		}
		if err := t.sleep(ctx, poll); err != nil {
			return fail("run jobvm doctor --stage first-job again", "wait for the jobs: %v", err)
		}
	}
}
