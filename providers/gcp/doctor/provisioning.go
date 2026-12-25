// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.provisioning: the launch brake and the jobs that got no runner
// after all retries (internal/provision, docs/architecture.md "Launch
// brake" and "Provisioning failures"). The check reads two state objects
// of the state bucket. It never writes.

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/provision"
	"github.com/jobvm/cli/provider"
)

// provisionWindow is the time in which a provisioning failure gives WARN.
const provisionWindow = 24 * time.Hour

func (c *Checker) provisioning(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	bucket := c.F.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		return skip("no JOBVM_STATE_BUCKET: the brake and the failure list are in the memory of each instance")
	}
	st := apiState{API: c.API, Bucket: bucket, Prefix: "state/"}
	env := envName(c.F.Env["JOBVM_ENV"])
	now := c.now()
	b, err := provision.ReadBrake(ctx, st, env)
	if err != nil {
		return c.stateErr("launch brake state", err)
	}
	fs, err := provision.ReadFailures(ctx, st, env)
	if err != nil {
		return c.stateErr("provisioning failure state", err)
	}
	recent := provision.Since(fs, now.Add(-provisionWindow))
	var details []string
	for i, f := range recent {
		if i == 5 {
			details = append(details, fmt.Sprintf("... and %d more", len(recent)-5))
			break
		}
		d := fmt.Sprintf("%s job %d (%s): %s", f.At.UTC().Format(time.RFC3339), f.JobID, f.Repo, f.Reason)
		if f.Detail != "" {
			d += ", " + f.Detail
		}
		if f.CheckRun != "" {
			d += ", check run " + f.CheckRun
		}
		details = append(details, d)
	}
	if !b.LastAssign.IsZero() {
		details = append(details, "last job assignment: "+b.LastAssign.UTC().Format(time.RFC3339))
	}
	details = append(details, fmt.Sprintf("the launch brake was on %d times so far", b.Trips))
	nJobs := fmt.Sprintf("%d jobs", len(recent))
	if len(recent) == 1 {
		nJobs = "1 job"
	}
	var res provider.Result
	switch {
	case b.On:
		res = warn("check https://www.githubstatus.com and the runner VM logs; this ends when GitHub gives a job to a new VM",
			"JobVM starts only one VM at a time since %s: the last %d new VMs got no job from GitHub. New jobs wait",
			b.Since.UTC().Format(time.RFC3339), b.Launches)
	case len(recent) > 0:
		res = warn("read the reason of each job; if a quota is full, run `jobvm quota plan`; if Google has no free VM, allow more zones or families; "+
			docsurl.Links("add the App permission \"checks: write\" to show a check run on the commit (docs/github-apps.md)"),
			"JobVM could not start a VM for %s in the last 24 hours (newest: job %d, %s)", nJobs, recent[0].JobID, recent[0].Reason)
	default:
		res = pass("Each job got a VM in the last 24 hours")
	}
	res.Details = details
	if res.Status == provider.Warn {
		for _, f := range recent {
			res.Items = append(res.Items, provider.Item{Name: fmt.Sprintf("Job %d, %s", f.JobID, f.Repo), Severity: provider.High,
				Problem: strings.TrimSuffix(events.ReasonWords(events.ProvisionFailed, events.Reason(f.Reason))+": "+f.Detail, ": ")})
		}
	}
	return res
}
