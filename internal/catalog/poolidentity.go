// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"strings"

	"github.com/jobvm/cli/internal/identity"
)

// PoolIdentityNote is the text of the controller log line and of the
// doctor check gcp.pool-repo-sa.
const PoolIdentityNote = "a job of a repository with its own service account (repo_service_accounts) " +
	"never takes a warm pool VM; this pool costs the idle price and serves no job"

// PoolsOnlyOwnIdentity returns the names of the warm pools that no job
// can take: each repository that can use the pool has its own service
// account. The launch skips the pool for such a job, because a pool VM
// boots with the default identity (server.go, the launch).
//
// The check is strict. A pool is in the result only when the data proves
// it:
//   - A fleet with allowed_repos: each entry must have an account. An
//     owner/* entry needs the owner/* key of the map. An owner/repo entry
//     needs its owner/repo key (only with repoScope) or the owner/* key.
//     An entry with a pattern in the owner, or a pattern in the
//     repository part, needs the owner/* key.
//   - A pool that any repository can use (a fleet without allowed_repos,
//     a preset pool, the default pool): each allowed owner (owners) must
//     have the owner/* key. With no allowed owners, any owner can send
//     jobs, and the pool is never in the result.
//   - A scale set fleet is never in the result: an organization scale set
//     gives its VMs the default identity.
//
// repoScope is true when the runner scope is "repo". With "org" or
// "auto", an owner/repo key can miss a job (identity.ScopeOwner), so
// only the owner/* keys count.
func (c *Catalog) PoolsOnlyOwnIdentity(m *identity.Map, repoScope bool, owners []string) []string {
	if c == nil || m.Len() == 0 {
		return nil
	}
	ownerHas := func(owner string) bool {
		return !hasMeta(owner) && m.For(owner, "", identity.ScopeOwner) != ""
	}
	allOwners := func() bool {
		if len(owners) == 0 {
			return false
		}
		for _, o := range owners {
			if !ownerHas(strings.TrimSpace(o)) {
				return false
			}
		}
		return true
	}
	covers := func(entry string) bool {
		owner, repo, ok := strings.Cut(strings.TrimSpace(entry), "/")
		if !ok || owner == "" || hasMeta(owner) {
			return false
		}
		if ownerHas(owner) {
			return true
		}
		return repoScope && repo != "" && !hasMeta(repo) && m.For(owner, repo, identity.ScopeRepo) != ""
	}
	var out []string
	for _, p := range c.Pools() {
		if p.Pool.EffectiveForge() != ForgeGitHub {
			continue // repo_service_accounts maps GitHub repositories only
		}
		f := c.Fleets[p.Fleet]
		switch {
		case p.Fleet == "" || f == nil:
			if allOwners() {
				out = append(out, p.Name)
			}
		case f.ScaleSet:
		case len(f.AllowedRepos) == 0:
			if allOwners() {
				out = append(out, p.Name)
			}
		default:
			all := true
			for _, e := range f.AllowedRepos {
				if !covers(e) {
					all = false
					break
				}
			}
			if all {
				out = append(out, p.Name)
			}
		}
	}
	return out
}

// hasMeta tells if s has a pattern character of path.Match.
func hasMeta(s string) bool { return strings.ContainsAny(s, `*?[\`) }
