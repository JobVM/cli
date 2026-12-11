// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package setup

import "github.com/jobvm/cli/internal/runnerscope"

// The GitHub App permissions of JobVM. This table is the single source:
// the manifest (manifestFor), the setup page, the doctor check gh.auth
// (internal/doctor) and the docs (README.md, docs/golden-setup.md,
// docs/github-apps.md) use it. Each entry names the code that needs it.

// Need tells when JobVM needs a permission.
type Need string

const (
	// NeedAlways: each install needs the permission.
	NeedAlways Need = "always"
	// NeedRepoRunners: only repository runners (runner_scope = "repo",
	// runner_scope = "auto" for a personal account, or a scale set with
	// a repository URL).
	NeedRepoRunners Need = "repo-runners"
	// NeedOrgRunners: only organization runners (runner_scope = "org",
	// runner_scope = "auto" for an organization, or a scale set with an
	// organization URL).
	NeedOrgRunners Need = "org-runners"
	// NeedRepoFiles: only the features that read repository files. The
	// setup page has an option to leave it out.
	NeedRepoFiles Need = "repo-files"
)

// Permission is one GitHub App permission of the manifest.
type Permission struct {
	Name  string // the manifest key, for example "actions"
	Level string // "read" or "write"
	Need  Need
	// Why tells what stops when the permission is missing. The doctor
	// prints it.
	Why string
}

// AppPermissions are all permissions that JobVM can ask for.
var AppPermissions = []Permission{
	{Name: "metadata", Level: "read", Need: NeedAlways,
		Why: "GitHub gives it to each App; the repository data (visibility, default branch) for the public repository guard and the git mirror"},
	{Name: "actions", Level: "write", Need: NeedAlways,
		Why: "read: the jobs, runs and the workflow_job and workflow_run webhooks; write: the re-run of a job after a spot preemption, the re-run of failed jobs, and the canary workflow dispatch"},
	{Name: "checks", Level: "write", Need: NeedAlways,
		Why: "the failed check run on the commit of a job that got no runner (server/provisionfail.go)"},
	{Name: "administration", Level: "write", Need: NeedRepoRunners,
		Why: "repository self-hosted runners: register (JIT config), list and remove them; GitHub has no smaller permission for repository runners, and a personal account has no organization runners"},
	{Name: "organization_self_hosted_runners", Level: "write", Need: NeedOrgRunners,
		Why: "organization self-hosted runners: register (JIT config), list and remove them, and read the runner groups"},
	{Name: "contents", Level: "read", Need: NeedRepoFiles,
		Why: "the repository config (.github/jobvm.yml, .github/runs-on.yml), the workflow file (matrix max-parallel cap, optimizer), and the git refs (cache write ref of a tag run, sticky disk save)"},
}

// PermOptions select the permissions of a manifest.
type PermOptions struct {
	RepoRunners bool // the install registers repository runners
	OrgRunners  bool // the install registers organization runners
	NoRepoFiles bool // leave out "contents: read"
	// Auto: runner_scope "auto". The runner kind follows the account
	// type of the owner (ForAccount). Before ForAccount, the options
	// want both runner permissions.
	Auto bool
}

// Wants tells if the options need the permission p.
func (o PermOptions) Wants(p Permission) bool {
	switch p.Need {
	case NeedRepoRunners:
		return o.RepoRunners || o.Auto || !o.OrgRunners // no runner kind set: repository runners
	case NeedOrgRunners:
		return o.OrgRunners || o.Auto
	case NeedRepoFiles:
		return !o.NoRepoFiles
	}
	return true
}

// Selected returns the permissions that the options need, in table order.
func (o PermOptions) Selected() []Permission {
	var out []Permission
	for _, p := range AppPermissions {
		if o.Wants(p) {
			out = append(out, p)
		}
	}
	return out
}

// ManifestPermissions returns the default_permissions of the manifest.
func (o PermOptions) ManifestPermissions() map[string]string {
	m := map[string]string{}
	for _, p := range o.Selected() {
		m[p.Name] = p.Level
	}
	return m
}

// ForAccount resolves runner_scope "auto" for an owner of the account
// type "Organization" or "User" (runnerscope.ForAccount): organization
// runners for an organization, repository runners for a personal
// account. The scale set runner kinds stay. Without Auto, it returns o.
func (o PermOptions) ForAccount(accountType string) PermOptions {
	if !o.Auto {
		return o
	}
	o.Auto = false
	if runnerscope.ForAccount(accountType) == runnerscope.Org {
		o.OrgRunners = true
	} else {
		o.RepoRunners = true
	}
	return o
}

// ScopeOptions returns the runner options for a runner_scope value
// ("repo", "org" or "auto") and the scale set URLs of the fleets. A
// scale set URL with a repository ("https://github.com/owner/repo")
// needs repository runners; another URL needs organization runners.
func ScopeOptions(scope string, scaleSetRepos []bool) PermOptions {
	var o PermOptions
	switch runnerscope.Normalize(scope) {
	case runnerscope.Org:
		o.OrgRunners = true
	case runnerscope.Auto:
		o.Auto = true
	default:
		o.RepoRunners = true
	}
	for _, repo := range scaleSetRepos {
		if repo {
			o.RepoRunners = true
		} else {
			o.OrgRunners = true
		}
	}
	return o
}
