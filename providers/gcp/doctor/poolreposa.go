// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The doctor check gcp.pool-repo-sa (docs/warm-pool.md): a warm pool
// that only repositories with their own service account can use. The
// launch skips the pool for such a job, so the pool serves no job. The
// controller logs the same rule at the start (cmd/controller/fleet.go).

import (
	"context"
	"strings"

	"github.com/jobvm/cli/internal/catalog"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/identity"
	"github.com/jobvm/cli/internal/runnerscope"
	"github.com/jobvm/cli/provider"
)

// poolRepoSAWhat tells what the check reads.
const poolRepoSAWhat = "the check reads allowed_repos of each fleet, allowed_owners, runner_scope and repo_service_accounts"

func (c *Checker) poolRepoSA(_ context.Context) provider.Result {
	m, err := identity.Parse(c.F.Get("JOBVM_REPO_SERVICE_ACCOUNTS", ""), nil)
	if err != nil {
		return skip("repo_service_accounts cannot be read (see gcp.repo-sa): %v", err)
	}
	if m == nil {
		return skip("no repository service accounts: each job can take a warm pool VM")
	}
	js := c.F.Get("JOBVM_CATALOG", "")
	if js == "" {
		return skip("no catalog: no warm pools")
	}
	cat, err := catalog.Parse([]byte(js))
	if err != nil {
		return skip("the catalog cannot be read: %v", err)
	}
	pools := cat.Pools()
	if len(pools) == 0 {
		return skip("no warm pools")
	}
	repoScope := runnerscope.Normalize(c.F.Get("JOBVM_RUNNER_SCOPE", "repo")) == runnerscope.Repo
	bad := cat.PoolsOnlyOwnIdentity(m, repoScope, c.F.List("JOBVM_ALLOWED_OWNERS"))
	if len(bad) == 0 {
		r := pass("%d warm pools: a repository without its own service account can use each pool", len(pools))
		r.Details = []string{poolRepoSAWhat + "; a pool open to all owners passes, because the check cannot list all repositories"}
		return r
	}
	r := warn(docsurl.Links("remove the pool, or let a repository without its own service account use it (allowed_repos); "+
		"a job of a repository with its own service account always gets a new VM (docs/warm-pool.md)"),
		"%d of %d warm pools serve no job: %s", len(bad), len(pools), strings.Join(bad, ", "))
	r.Details = append([]string{catalog.PoolIdentityNote}, poolRepoSAWhat)
	for _, p := range bad {
		r.Details = append(r.Details, p+": only repositories with their own service account can use it")
	}
	return r
}
