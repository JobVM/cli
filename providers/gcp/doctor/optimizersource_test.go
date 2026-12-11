// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

// insightsOn is the env of an install with the console and the insights
// tables.
func insightsOn(mode string) []map[string]any {
	return []map[string]any{envItem("JOBVM_CONSOLE", "true"), envItem("JOBVM_OPTIMIZER_SOURCE", mode),
		envItem("JOBVM_INSIGHTS_DATASET", "p1.jobvm_insights"), envItem("JOBVM_INSIGHTS_TABLES", "true")}
}

// grantBigQuery gives the controller the roles of optimizer_source.tf.
func grantBigQuery(f *fakeAPI, jobUser bool, access string) {
	b := []any{map[string]any{"role": "roles/compute.instanceAdmin.v1", "members": []string{"serviceAccount:" + ctlSA}}}
	if jobUser {
		b = append(b, map[string]any{"role": "roles/bigquery.jobUser", "members": []string{"serviceAccount:" + ctlSA}})
	}
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": b})
	var acc []any
	if access != "" {
		acc = append(acc, map[string]any{"role": access, "userByEmail": ctlSA})
	}
	acc = append(acc, map[string]any{"role": "OWNER", "userByEmail": "someone@example.com"})
	f.set("GET", bigqueryAPI+"projects/p1/datasets/jobvm_insights", map[string]any{"access": acc})
}

func TestOptimizerSource(t *testing.T) {
	srv := statusServer(t, 200)
	run := func(f *fakeAPI) provider.Result {
		return runCheck(t, checker(t, f, srv, nil), "gcp.optimizer-source")
	}

	want(t, run(healthy(srv.URL)), provider.Pass, "only with enable_console")
	want(t, run(healthy(srv.URL, envItem("JOBVM_CONSOLE", "true"), envItem("JOBVM_OPTIMIZER_SOURCE", "logging"))), provider.Pass, "Cloud Logging")
	want(t, run(healthy(srv.URL, envItem("JOBVM_CONSOLE", "true"))), provider.Pass, "auto: Cloud Logging (no insights tables")

	// bigquery without the tables: each run fails.
	r := run(healthy(srv.URL, envItem("JOBVM_CONSOLE", "true"), envItem("JOBVM_OPTIMIZER_SOURCE", "bigquery"),
		envItem("JOBVM_INSIGHTS_DATASET", "p1.jobvm_insights")))
	want(t, r, provider.Fail, "without the insights tables")

	// The BigQuery source with its roles.
	f := healthy(srv.URL, insightsOn("auto")...)
	grantBigQuery(f, true, "READER")
	want(t, run(f), provider.Pass, "BigQuery (optimizer_source = auto)")
	f = healthy(srv.URL, insightsOn("bigquery")...)
	grantBigQuery(f, true, "roles/bigquery.dataViewer")
	want(t, run(f), provider.Pass, "BigQuery (optimizer_source = bigquery)")

	// Missing roles: auto falls back, bigquery fails.
	f = healthy(srv.URL, insightsOn("auto")...)
	grantBigQuery(f, false, "READER")
	want(t, run(f), provider.Warn, "lacks roles/bigquery.jobUser on the project; each optimizer run falls back")
	f = healthy(srv.URL, insightsOn("bigquery")...)
	grantBigQuery(f, true, "")
	want(t, run(f), provider.Fail, "lacks roles/bigquery.dataViewer on the dataset p1.jobvm_insights")

	// The dataset does not exist.
	f = healthy(srv.URL, insightsOn("auto")...)
	grantBigQuery(f, true, "READER")
	f.set("GET", bigqueryAPI+"projects/p1/datasets/jobvm_insights", &HTTPError{Code: 404})
	want(t, run(f), provider.Fail, "not found")

	// A value that is not valid is auto, with a WARN.
	r = run(healthy(srv.URL, envItem("JOBVM_CONSOLE", "true"), envItem("JOBVM_OPTIMIZER_SOURCE", "bq")))
	want(t, r, provider.Warn, `"bq" is not valid`)
	if r.Fix == "" {
		t.Error("no fix for a value that is not valid")
	}
}
