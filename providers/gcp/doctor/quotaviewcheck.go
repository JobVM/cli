// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.quota-view: the quota view of the launcher (JOBVM_QUOTA_AWARE,
// default true; docs/capacity-advice.md, "Quota-aware launches"). The
// view reads the CPUS-PER-VM-FAMILY limits of the newer families (C4D
// and N4A are the first default families) and the Hyperdisk Balanced
// limits (HDB-TOTAL-GB, HDB-TOTAL-IOPS, HDB-TOTAL-THROUGHPUT) with the
// Cloud Quotas API. It needs roles/cloudquotas.viewer. Terraform grants this role only with
// enable_console = true or quota_forecast = true (terraform/quotas.tf).
// The check also shows the PREEMPTIBLE_CPUS quota of the home region:
// where it has a limit, spot VMs count on it and not on the family
// quota.
//
// Reads: the project IAM policy (shared with the other checks) and one
// regions.get of the home region.
//
// PASS: the view is off, or the controller has the role. WARN: the view
// is on, and the controller has no roles/cloudquotas.viewer: the view
// leaves out the family and Hyperdisk limits and does not skip a full
// family or Hyperdisk quota.

import (
	"context"
	"fmt"

	"github.com/jobvm/cli/provider"
)

func (c *Checker) quotaView(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	on, ok := c.boolEnv("JOBVM_QUOTA_AWARE", true)
	if !ok {
		return warn("set JOBVM_QUOTA_AWARE to true or false", "JOBVM_QUOTA_AWARE %q is not true or false (read as true)", c.F.Get("JOBVM_QUOTA_AWARE", ""))
	}
	if !on {
		return pass("quota-aware launches are off (JOBVM_QUOTA_AWARE = false): the launcher does not skip a full quota before the insert")
	}
	var details []string
	var region struct {
		Quotas []struct {
			Metric string  `json:"metric"`
			Limit  float64 `json:"limit"`
			Usage  float64 `json:"usage"`
		} `json:"quotas"`
	}
	if err := c.API.Get(ctx, computeAPI+"projects/"+c.F.Project+"/regions/"+c.F.Region, &region); err != nil {
		details = append(details, readErrs.Line("regions.get "+c.F.Region+": "+err.Error()))
	} else {
		line := "no PREEMPTIBLE_CPUS limit in " + c.F.Region + ": spot VMs count on the family quotas"
		for _, q := range region.Quotas {
			if q.Metric == preemptibleCPUs && q.Limit > 0 {
				line = fmt.Sprintf("PREEMPTIBLE_CPUS in %s: limit %g, usage %g: spot VMs count on this quota, not on the family quotas", c.F.Region, q.Limit, q.Usage)
			}
		}
		details = append(details, line)
	}
	p, err := c.projectPolicy(ctx)
	if err != nil {
		r := c.apiErr("project IAM policy", err)
		r.Details = append(details, r.Details...)
		return r
	}
	sa := c.F.ControllerSA()
	if !hasRole(p.roles("serviceAccount:"+sa), "roles/cloudquotas.viewer") {
		r := warn("grant roles/cloudquotas.viewer to "+sa+" (Terraform grants it with enable_console = true or quota_forecast = true)",
			"the controller has no roles/cloudquotas.viewer: the quota view cannot read the CPUS-PER-VM-FAMILY limits (C4D, N4A and the other newer families) and the Hyperdisk Balanced limits (HDB-TOTAL-GB, HDB-TOTAL-IOPS, HDB-TOTAL-THROUGHPUT), and does not skip a full family or Hyperdisk quota")
		r.Details = details
		return r
	}
	r := pass("quota-aware launches on: the controller can read the regional, the family and the Hyperdisk limits")
	r.Details = details
	return r
}
