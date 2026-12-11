// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestQuotaViewCheck(t *testing.T) {
	srv := statusServer(t, 200)

	f := healthy(srv.URL)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.quota-view"), provider.Pass, "no PREEMPTIBLE_CPUS limit in us-central1")

	f.set("GET", computeAPI+"projects/p1/regions/us-central1", map[string]any{"quotas": []any{
		map[string]any{"metric": "CPUS", "limit": 200, "usage": 0},
		map[string]any{"metric": "PREEMPTIBLE_CPUS", "limit": 50, "usage": 4},
	}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.quota-view"), provider.Pass, "PREEMPTIBLE_CPUS in us-central1: limit 50, usage 4")

	// enable_console = false and quota_forecast = false: Terraform grants
	// no roles/cloudquotas.viewer.
	f.set("POST", crmAPI+"projects/p1:getIamPolicy", map[string]any{"bindings": []any{
		map[string]any{"role": "roles/compute.instanceAdmin.v1", "members": []string{"serviceAccount:" + ctlSA}},
	}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.quota-view")
	want(t, r, provider.Warn, "no roles/cloudquotas.viewer")
	want(t, r, provider.Warn, "PREEMPTIBLE_CPUS in us-central1")

	f.set("POST", crmAPI+"projects/p1:getIamPolicy", &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.quota-view"), provider.Skip, "no permission")

	f = healthy(srv.URL, envItem("JOBVM_QUOTA_AWARE", "false"))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.quota-view"), provider.Pass, "off")
	f = healthy(srv.URL, envItem("JOBVM_QUOTA_AWARE", "maybe"))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.quota-view"), provider.Warn, "not true or false")
}
