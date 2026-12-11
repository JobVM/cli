// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

func envKV(k, v string) map[string]any { return map[string]any{"name": k, "value": v} }

const budgetSA = "jobvm-budget@p1.iam.gserviceaccount.com"
const budgetSub = "projects/p1/subscriptions/jobvm-budget-push"

func TestSpendCheck(t *testing.T) {
	srv := statusServer(t, 200)

	// Nothing set: no check.
	for _, ch := range checker(t, healthy(srv.URL), srv, nil).Checks() {
		if ch.ID == "gcp.spend" {
			t.Fatal("gcp.spend without spend settings")
		}
	}

	// Limits that do not fit together.
	f := healthy(srv.URL, envKV("JOBVM_SPEND_LIMIT_DAILY_USD", "500"), envKV("JOBVM_SPEND_LIMIT_MONTHLY_USD", "100"),
		envKV("JOBVM_STATE_BUCKET", "ab"))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.spend"), provider.Fail, "the daily limit never applies")

	// Good limits and caps.
	f = healthy(srv.URL, envKV("JOBVM_SPEND_LIMIT_DAILY_USD", "50"), envKV("JOBVM_SPEND_LIMIT_MONTHLY_USD", "1000"),
		envKV("JOBVM_SPEND_LIMIT_OWNERS", "acme=200"), envKV("JOBVM_MAX_VMS", "40"), envKV("JOBVM_MAX_VCPUS", "320"),
		envKV("JOBVM_STATE_BUCKET", "ab"))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.spend"), provider.Pass, "caps: max_vms 40, max_vcpus 320")

	// Budget stop: the subscription is missing.
	budget := []map[string]any{envKV("JOBVM_STATE_BUCKET", "ab"), envKV("JOBVM_BUDGET_PUSH_SA", budgetSA),
		envKV("JOBVM_BUDGET_SUBSCRIPTION", budgetSub), envKV("JOBVM_BUDGET_STOP_PERCENT", "100")}
	f = healthy(srv.URL, budget...)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.spend"), provider.Fail, "does not exist")

	// The subscription pushes to the controller with the right account.
	f.set("GET", pubsubAPI+budgetSub, map[string]any{"topic": "projects/p1/topics/jobvm-budget", "state": "ACTIVE",
		"pushConfig": map[string]any{"pushEndpoint": srv.URL + "/budget",
			"oidcToken": map[string]any{"serviceAccountEmail": budgetSA, "audience": srv.URL}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.spend"), provider.Pass, "budget stop: "+budgetSub)

	// Another account signs the push: the controller refuses each notice.
	f.set("GET", pubsubAPI+budgetSub, map[string]any{"pushConfig": map[string]any{"pushEndpoint": srv.URL + "/budget",
		"oidcToken": map[string]any{"serviceAccountEmail": "other@p1.iam.gserviceaccount.com"}}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.spend"), provider.Fail, "signs as")

	// No permission to read it: skip, not fail.
	f.set("GET", pubsubAPI+budgetSub, &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.spend"), provider.Skip, "no permission")

	// Limits without a shared state bucket: a warning.
	f = healthy(srv.URL, envKV("JOBVM_SPEND_LIMIT_DAILY_USD", "50"))
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.spend"), provider.Warn, "JOBVM_STATE_BUCKET")
}
