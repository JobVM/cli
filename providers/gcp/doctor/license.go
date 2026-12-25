// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The doctor check gcp.license (docs/license.md). It reads the license
// state of the controller from the state bucket. It never fails: the
// license never stops jobs, so the worst result is WARN. It never shows
// the lease token.

import (
	"context"

	"github.com/jobvm/cli/internal/license"
	"github.com/jobvm/cli/internal/vendortel"
	"github.com/jobvm/cli/provider"
)

// licenseCheck is gcp.license.
func (c *Checker) licenseCheck(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	bucket := c.F.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		return warn("apply the Terraform module: it sets JOBVM_STATE_BUCKET",
			"no JOBVM_STATE_BUCKET: the license lease is in the memory of each instance, and a restart loses it")
	}
	st := apiState{API: c.API, Bucket: bucket, Prefix: "state/"}
	s, err := license.Read(ctx, st, envName(c.F.Env["JOBVM_ENV"]), license.DefaultVerifier(), c.now(), c.F.Project)
	if err != nil {
		res := c.stateErr("license state", err)
		if res.Status == provider.Fail {
			res.Status = provider.Warn
		}
		return res
	}
	// The text tells if the runner cap applies (license_enforce).
	s.SetEnforce(c.F.Env["JOBVM_LICENSE_ENFORCE"])
	res := license.DoctorResult(s, c.F.Get("JOBVM_LICENSE_REFRESH", "true") != "false", "license_id")
	res.Details = append(res.Details, enforceDetail(c.F.Env["JOBVM_LICENSE_ENFORCE"]))
	return res
}

// vendorTelemetryCheck is gcp.vendor-telemetry: the state of the daily
// vendor telemetry (docs/telemetry.md). Information only: it never fails.
func (c *Checker) vendorTelemetryCheck(context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	return vendortel.DoctorResult(c.F.Get, "vendor_telemetry = false")
}

// enforceDetail tells if the install applies degraded mode. The controller
// enforces only with JOBVM_LICENSE_ENFORCE=true (license_enforce; the
// default is false until 2027-02-12). It reads the value
// as the controller does (license.ParseEnforce).
func enforceDetail(v string) string {
	if license.ParseEnforce(v) {
		return "license_enforce: true: without a valid lease after the grace, at most 2 runners at the same time"
	}
	return "license_enforce: false: warnings only, no runner cap"
}
