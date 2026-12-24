// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// Job usage metering: the doctor check gcp.job-usage and the state target
// of "jobvm usage" (docs/usage-metering.md). Both read the counts of the
// controller from the state bucket with internal/usage.

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"strconv"

	"github.com/jobvm/cli/internal/usage"
	"github.com/jobvm/cli/provider"
)

// JobLimit reads JOBVM_JOB_LIMIT_MONTHLY from the controller env. A bad
// value gives 0 and a text for the result.
func (f *Facts) JobLimit() (int64, string) {
	v := f.Get("JOBVM_JOB_LIMIT_MONTHLY", "")
	if v == "" {
		return 0, ""
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Sprintf("JOBVM_JOB_LIMIT_MONTHLY=%q is not 0 or a positive whole number", v)
	}
	return n, ""
}

// jobUsage is gcp.job-usage: the job count of this month, the limit, the
// percent and the last 3 months. It warns at 80% of the limit or more. It
// never fails: the limit is soft.
func (c *Checker) jobUsage(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	limit, bad := c.F.JobLimit()
	bucket := c.F.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		return warn("apply the Terraform module: it sets JOBVM_STATE_BUCKET",
			"no JOBVM_STATE_BUCKET: each controller instance counts its jobs in memory, and a restart loses the counts")
	}
	st := apiState{API: c.API, Bucket: bucket, Prefix: "state/"}
	r, err := usage.BuildReport(ctx, st, envName(c.F.Env["JOBVM_ENV"]), limit, 3, c.now())
	if err != nil {
		res := apiErr("job usage state", err)
		if res.Status == provider.Fail {
			res.Status = provider.Warn // a soft meter never fails the doctor
		}
		return res
	}
	details := r.Lines(3, "job_limit_monthly")
	switch {
	case bad != "":
		res := warn("set job_limit_monthly in Terraform to 0 or a whole number and apply", "%s", bad)
		res.Details = details
		return res
	case r.Level == usage.LevelOver:
		res := warn("jobs still run; to stay within the license, move to a larger tier and raise job_limit_monthly",
			"%s; the limit is reached", r.Summary())
		res.Details = details
		return res
	case r.Level == usage.LevelWarning:
		res := warn(docsurl.Links("jobs still run; plan a larger tier if the count keeps growing (docs/license.md)"),
			"%s; 80%% of the limit is reached", r.Summary())
		res.Details = details
		return res
	case r.NotFound > 0:
		res := warn("run jobvm doctor again", "%s", r.Summary())
		res.Details = details
		return res
	}
	res := pass("%s", r.Summary())
	res.Details = details
	return res
}

// UsageTarget finds the state store, the environment and the job limit
// of an install for "jobvm usage".
func UsageTarget(ctx context.Context, api *HTTPAPI, o provider.DoctorOptions) (provider.StateStore, string, int64, error) {
	f := Discover(ctx, api, o)
	if f.Service == nil {
		return nil, "", 0, fmt.Errorf("controller service %s-controller not found in %s/%s: %v", o.Name, o.Project, o.Region, f.ServiceErr)
	}
	bucket := f.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		return nil, "", 0, fmt.Errorf("the controller has no JOBVM_STATE_BUCKET: the job counts are in the memory of each instance")
	}
	limit, bad := f.JobLimit()
	if bad != "" {
		return nil, "", 0, fmt.Errorf("%s", bad)
	}
	return &GCSState{API: api, Bucket: bucket, Prefix: "state/"}, envName(f.Env["JOBVM_ENV"]), limit, nil
}

// ControllerEnv returns the value of key in the env of the controller
// service. ok is false when the service is not found.
func ControllerEnv(ctx context.Context, api *HTTPAPI, o provider.DoctorOptions, key string) (v string, ok bool) {
	f := Discover(ctx, api, o)
	if f.Service == nil {
		return "", false
	}
	return f.Env[key], true
}
