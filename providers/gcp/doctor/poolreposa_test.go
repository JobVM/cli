// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestPoolRepoSA(t *testing.T) {
	srv := statusServer(t, 200)
	env := func(sa, cat string) *fakeAPI {
		return healthy(srv.URL,
			map[string]any{"name": "JOBVM_REPO_SERVICE_ACCOUNTS", "value": sa},
			map[string]any{"name": "JOBVM_CATALOG", "value": cat})
	}
	webOnly := `{"acme/web": "` + appSA + `"}`
	fleets := `{"fleets": {
		"wp":   {"labels": "cpu=2", "pool": {"size": 1}, "allowed_repos": ["acme/web"]},
		"open": {"labels": "cpu=2", "pool": {"size": 1}}}}`

	// The fleet wp can serve only acme/web, and acme/web has its own account.
	r := runCheck(t, checker(t, env(webOnly, fleets), srv, nil), "gcp.pool-repo-sa")
	want(t, r, provider.Warn, "1 of 2 warm pools serve no job: fleet-wp")
	if !strings.Contains(r.Fix, "allowed_repos") {
		t.Errorf("fix %q", r.Fix)
	}

	// The owner key covers all repositories of acme (JOBVM_ALLOWED_OWNERS
	// is acme): also the open fleet serves no job.
	r = runCheck(t, checker(t, env(`{"acme/*": "`+otherSA+`"}`, fleets), srv, nil), "gcp.pool-repo-sa")
	want(t, r, provider.Warn, "2 of 2 warm pools serve no job: fleet-open, fleet-wp")

	// Another repository can use the pool: PASS.
	other := `{"fleets": {"wp": {"labels": "cpu=2", "pool": {"size": 1}, "allowed_repos": ["acme/web", "acme/api"]}}}`
	want(t, runCheck(t, checker(t, env(webOnly, other), srv, nil), "gcp.pool-repo-sa"), provider.Pass, "1 warm pools")

	// No pools: SKIP.
	want(t, runCheck(t, checker(t, env(webOnly, `{"fleets": {"wp": {"labels": "cpu=2"}}}`), srv, nil), "gcp.pool-repo-sa"), provider.Skip, "no warm pools")

	// Without repo_service_accounts: no check.
	for _, ch := range checker(t, healthy(srv.URL), srv, nil).Checks() {
		if ch.ID == "gcp.pool-repo-sa" {
			t.Error("gcp.pool-repo-sa without repo_service_accounts")
		}
	}
}
