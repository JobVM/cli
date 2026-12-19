// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// Job usage metering: the doctor check hl.job-usage and the state target
// of "jobvm usage" (docs/usage-metering.md). Both read the state folder of
// the controller with internal/usage. They only read.

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/license"
	"github.com/jobvm/cli/internal/usage"
	"github.com/jobvm/cli/internal/vendortel"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/filestate"
)

// StateDir returns the state folder of the controller: JOBVM_STATE_DIR,
// else the folder "state" next to the journal file (the same rule as
// providers/homelab).
func StateDir(env map[string]string) string {
	if d := env["JOBVM_STATE_DIR"]; d != "" {
		return d
	}
	j := env["JOBVM_JOURNAL"]
	if j == "" {
		j = "/var/lib/jobvm/tasks.jsonl"
	}
	return filepath.Join(filepath.Dir(j), "state")
}

// usageSettings returns the state store, the environment and the job
// limit from the env file.
func usageSettings(env map[string]string) (provider.StateStore, string, int64, error) {
	var limit int64
	if v := env["JOBVM_JOB_LIMIT_MONTHLY"]; v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return nil, "", 0, fmt.Errorf("JOBVM_JOB_LIMIT_MONTHLY=%q is not 0 or a positive whole number", v)
		}
		limit = n
	}
	e := env["JOBVM_ENV"]
	if e == "" {
		e = "production"
	}
	return &filestate.FileState{Dir: StateDir(env)}, e, limit, nil
}

// UsageTarget reads the env file (empty: DefaultEnvFile) for "jobvm usage".
func UsageTarget(envFile string) (provider.StateStore, string, int64, error) {
	if envFile == "" {
		envFile = DefaultEnvFile
	}
	env, err := ReadEnvFile(envFile)
	if err != nil {
		return nil, "", 0, err
	}
	return usageSettings(env)
}

// jobUsage is hl.job-usage: the job count of this month, the limit, the
// percent and the last 3 months. It warns at 80% of the limit or more.
// It never fails: the limit is soft.
func (c *checker) jobUsage(ctx context.Context) provider.Result {
	st, env, limit, err := usageSettings(c.env)
	if err != nil {
		return warn("set JOBVM_JOB_LIMIT_MONTHLY in "+c.file+" to 0 or a whole number", "%v", err)
	}
	r, err := usage.BuildReport(ctx, st, env, limit, 3, time.Now())
	if err != nil {
		return warn("run jobvm doctor as a user that can read "+StateDir(c.env), "cannot read the job counts: %v", err)
	}
	details := r.Lines(3, "JOBVM_JOB_LIMIT_MONTHLY")
	reason := r.Summary()
	var res provider.Result
	switch r.Level {
	case usage.LevelOver:
		res = warn("jobs still run; to stay within the license, move to a larger tier and raise JOBVM_JOB_LIMIT_MONTHLY", "%s; the limit is reached", reason)
	case usage.LevelWarning:
		res = warn(docsurl.Links("jobs still run; plan a larger tier if the count keeps growing (docs/license.md)"), "%s; 80%% of the limit is reached", reason)
	default:
		res = pass("%s", reason)
	}
	res.Details = details
	return res
}

// licenseCheck is hl.license: the license state from the state folder
// (docs/license.md). It never fails.
func (c *checker) licenseCheck(ctx context.Context) provider.Result {
	st, env, _, err := usageSettings(c.env)
	if err != nil {
		return warn("fix "+c.file, "%v", err)
	}
	s, err := license.Read(ctx, st, env, license.DefaultVerifier(), time.Now(), "")
	if err != nil {
		return warn("run jobvm doctor as a user that can read "+StateDir(c.env), "cannot read the license state: %v", err)
	}
	// The text tells if the runner cap applies (license_enforce).
	s.SetEnforce(c.env["JOBVM_LICENSE_ENFORCE"])
	return license.DoctorResult(s, c.get("JOBVM_LICENSE_REFRESH", "true") != "false", "JOBVM_LICENSE_ID in "+c.file)
}

// vendorTelemetryCheck is hl.vendor-telemetry: the state of the daily
// vendor telemetry from the env file (docs/telemetry.md). Information
// only: it never fails.
func (c *checker) vendorTelemetryCheck(context.Context) provider.Result {
	get := func(k, def string) string {
		if v := strings.TrimSpace(c.env[k]); v != "" {
			return v
		}
		return def
	}
	return vendortel.DoctorResult(get, "JOBVM_VENDOR_TELEMETRY=false in the env file")
}
