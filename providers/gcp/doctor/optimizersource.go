// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.optimizer-source: the data source of the optimizer rules (Terraform
// optimizer_source; docs/optimize.md, "Data source"). The rules run only
// with enable_console. The BigQuery source needs the insights dataset and
// its daily tables (insights and insights_tables), roles/bigquery.jobUser
// on the project and read access to the dataset.
//
// Reads: the project IAM policy (shared with the other checks) and one
// datasets.get of the insights dataset (only for the BigQuery source).
// The linked log dataset is not read.
//
// PASS: the console is off, the source is Cloud Logging, or BigQuery with
// its roles. FAIL: optimizer_source = bigquery without the tables (each
// run fails), or without a role. WARN: auto without a role (each run
// falls back to Cloud Logging), or a value that is not valid.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// datasetReadRoles give read access to a dataset (the basic roles of the
// dataset access list and the IAM roles).
var datasetReadRoles = []string{"READER", "WRITER", "OWNER",
	"roles/bigquery.dataViewer", "roles/bigquery.dataEditor", "roles/bigquery.dataOwner", "roles/bigquery.admin"}

func (c *Checker) optimizerSource(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	mode := strings.ToLower(strings.TrimSpace(c.F.Get("JOBVM_OPTIMIZER_SOURCE", "auto")))
	badValue := ""
	if !slices.Contains([]string{"auto", "logging", "bigquery"}, mode) {
		badValue, mode = mode, "auto"
	}
	ret := func(r provider.Result) provider.Result {
		if badValue != "" {
			r.Status = core.Worse(r.Status, provider.Warn)
			r.Details = append([]string{fmt.Sprintf("JOBVM_OPTIMIZER_SOURCE %q is not valid (read as auto)", badValue)}, r.Details...)
			if r.Fix == "" {
				r.Fix = "set optimizer_source to auto, logging or bigquery"
			}
		}
		return r
	}
	if c.F.Get("JOBVM_CONSOLE", "") != "true" {
		return ret(pass("the optimizer rules run only with enable_console = true; the source (%s) is not used", mode))
	}
	if mode == "logging" {
		return ret(pass("Cloud Logging (optimizer_source = logging)"))
	}
	ds := c.F.Get("JOBVM_INSIGHTS_DATASET", "")
	tables := c.F.Get("JOBVM_INSIGHTS_TABLES", "") == "true"
	if ds == "" || !tables || !datasetRe.MatchString(ds) {
		if mode == "bigquery" {
			return ret(fail("set insights = true and insights_tables = true, or optimizer_source = \"auto\", and terraform apply",
				"optimizer_source = bigquery without the insights tables (insights_tables): each optimizer run fails"))
		}
		return ret(pass("auto: Cloud Logging (no insights tables; insights_tables = true gives the BigQuery source)"))
	}
	// The BigQuery source: the roles of the controller.
	sa := c.F.ControllerSA()
	p, err := c.projectPolicy(ctx)
	if err != nil {
		return ret(c.apiErr("project IAM policy", err))
	}
	have := p.roles("serviceAccount:" + sa)
	var missing []string
	if !hasRole(have, "roles/bigquery.jobUser") && !hasRole(have, "roles/bigquery.user") && !hasRole(have, "roles/bigquery.admin") {
		missing = append(missing, "roles/bigquery.jobUser on the project")
	}
	read := slices.ContainsFunc(datasetReadRoles, func(r string) bool { return strings.HasPrefix(r, "roles/") && hasRole(have, r) })
	if !read {
		i := strings.LastIndex(ds, ".") // a dataset ID has no dot
		project, dataset := ds[:i], ds[i+1:]
		var d struct {
			Access []struct {
				Role        string `json:"role"`
				UserByEmail string `json:"userByEmail"`
				IAMMember   string `json:"iamMember"`
			} `json:"access"`
		}
		if err := c.API.Get(ctx, bigqueryAPI+"projects/"+project+"/datasets/"+dataset, &d); err != nil {
			if IsNotFound(err) {
				return ret(fail("terraform apply (insights = true)", "insights dataset %s not found", ds))
			}
			return ret(c.apiErr("get dataset "+ds, err))
		}
		for _, a := range d.Access {
			if (strings.EqualFold(a.UserByEmail, sa) || a.IAMMember == "serviceAccount:"+sa) && slices.Contains(datasetReadRoles, a.Role) {
				read = true
			}
		}
		if !read {
			missing = append(missing, "roles/bigquery.dataViewer on the dataset "+ds)
		}
	}
	if len(missing) == 0 {
		return ret(pass("BigQuery (optimizer_source = %s): the dataset %s, its tables and the roles of the controller", mode, ds))
	}
	fix := "terraform apply (optimizer_source.tf grants the roles), or grant " + strings.Join(missing, " and ") + " to " + sa
	if mode == "bigquery" {
		return ret(fail(fix, "optimizer_source = bigquery: the controller lacks %s; each optimizer run fails", strings.Join(missing, " and ")))
	}
	r := warn(fix, "auto: the controller lacks %s; each optimizer run falls back to Cloud Logging", strings.Join(missing, " and "))
	r.Details = []string{"the source of each run shows on the console page Optimize (result.source)"}
	return ret(r)
}
