// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/runnerscope"
	"github.com/jobvm/cli/provider"
)

// The check gh.runner-scope: for each allowed owner, the account type,
// the runner scope that the controller resolves, and the runner
// permission of the installation of that owner. gh.auth compares the
// App with the scope; this check looks at each installation, because an
// owner must accept a new App permission on its installation before it
// takes effect. The result has logins, account types and permission
// names only, never a token or a key.

// scopeInstall is one App installation of GET /app/installations.
type scopeInstall struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"account"`
	TargetType string `json:"target_type"`
	// RepositorySelection is "all" or "selected".
	RepositorySelection string            `json:"repository_selection"`
	Permissions         map[string]string `json:"permissions"`
}

// runnerPerm returns the App permission that the runner API of a scope
// needs: "administration" for repository runners,
// "organization_self_hosted_runners" for organization runners.
func runnerPerm(scope string) string {
	if scope == runnerscope.Org {
		return "organization_self_hosted_runners"
	}
	return "administration"
}

// installLink returns the settings page of an installation, where an
// owner accepts new permissions.
func (g *GitHubChecks) installLink(i scopeInstall) string {
	if i.Account.Type == "Organization" || i.TargetType == "Organization" {
		return g.web() + fmt.Sprintf("/organizations/%s/settings/installations/%d", url.PathEscape(i.Account.Login), i.ID)
	}
	return g.web() + fmt.Sprintf("/settings/installations/%d", i.ID)
}

// accountType returns the type of an account without an installation
// (GET /users/NAME with the CLI token), or "".
func (g *GitHubChecks) accountType(ctx context.Context, owner string) string {
	var u struct {
		Type string `json:"type"`
	}
	if _, err := g.GH.Get(ctx, g.CLIToken, "/users/"+url.PathEscape(owner), &u); err != nil {
		return ""
	}
	return u.Type
}

func (g *GitHubChecks) runnerScopes(ctx context.Context) provider.Result {
	c, err := g.credential(ctx)
	if err != nil {
		return provider.Result{Status: provider.Skip, Reason: "cannot read the credential: " + Trunc(err.Error(), 120)}
	}
	config := g.appScope()
	if !runnerscope.Valid(config) {
		return provider.Result{Status: provider.Fail, Reason: fmt.Sprintf("runner_scope %q is not valid", config),
			Fix: `set runner_scope to "auto", "repo" or "org"`}
	}
	var inst []scopeInstall
	if c.Kind == "app" {
		a, err := g.app(c)
		if err != nil {
			return provider.Result{Status: provider.Skip, Reason: "App key: " + err.Error()}
		}
		jwt, err := a.JWT()
		if err != nil {
			return provider.Result{Status: provider.Skip, Reason: "App JWT: " + err.Error()}
		}
		if _, err := g.GH.Get(ctx, jwt, "/app/installations?per_page=100", &inst); err != nil {
			return provider.Result{Status: provider.Skip, Reason: "GET /app/installations: " + Trunc(err.Error(), 80)}
		}
	}
	owners := []string(nil)
	if g.Install != nil {
		owners = g.Install.Owners
	}
	if len(owners) == 0 {
		for _, i := range inst {
			owners = append(owners, i.Account.Login)
		}
	}
	if len(owners) == 0 {
		return provider.Result{Status: provider.Skip, Reason: "no allowed owners and no installations"}
	}
	byLogin := map[string]scopeInstall{}
	for _, i := range inst {
		byLogin[strings.ToLower(i.Account.Login)] = i
	}
	r := provider.Result{Status: provider.Pass}
	var summary, fails, warns, fixes []string
	for _, o := range owners {
		i, installed := byLogin[strings.ToLower(o)]
		typ := i.Account.Type
		if typ == "" {
			typ = g.accountType(ctx, o)
		}
		// The same resolver as the controller (internal/runnerscope),
		// with the installation permissions of this check.
		res := &runnerscope.Resolver{Config: config}
		if installed {
			perms := i.Permissions
			res.Permissions = func(context.Context, int64) (map[string]string, error) { return perms, nil }
		}
		scope, serr := res.Scope(ctx, o, i.ID, typ)
		shownType := typ
		if shownType == "" {
			shownType = "unknown"
		}
		line := fmt.Sprintf("%s: account %s, runner_scope %q", o, shownType, config)
		switch {
		case serr != nil:
			line += ", scope not known"
			warns = append(warns, o+": the account type is not known")
			fixes = append(fixes, "check the spelling of "+o+" in allowed_owners, or install the App on "+o)
			r.Details = append(r.Details, line)
			continue
		case strings.EqualFold(typ, "User") && scope == runnerscope.Org:
			line += ", scope org"
			fails = append(fails, o+" is a personal account: it has no organization runners")
			fixes = append(fixes, `set runner_scope = "auto" (repository runners for a personal account) or "repo"`)
			r.Details = append(r.Details, line)
			continue
		}
		need := runnerPerm(scope)
		line += fmt.Sprintf(", scope %s: needs %s: write", scope, need)
		switch {
		case c.Kind != "app":
			line += " (a token credential: gh.auth checks the token scopes)"
		case !installed:
			line += ": no installation (gh.auth)"
			// gh.auth fails for this owner and has the steps: one problem, one row.
		case permOK(i.Permissions[need], "write"):
			line += ": the installation has it"
		default:
			have := i.Permissions[need]
			if have == "" {
				have = "none"
			}
			line += fmt.Sprintf(": the installation has %s", have)
			why := "repository runners"
			if scope == runnerscope.Org {
				why = "organization runners"
			}
			msg := fmt.Sprintf("the installation of %s lacks %s: write (%s)", o, need, why)
			if strings.EqualFold(typ, "User") {
				msg += "; a personal account has no organization runners, so the repository runner API needs it"
			}
			fails = append(fails, msg)
			fixes = append(fixes, fmt.Sprintf("give the App %q: \"Read and write\" in its settings (gh.auth has the link), then an owner of %s accepts the new permission at %s",
				permTitle(need), o, g.installLink(i)))
		}
		summary = append(summary, o+" "+scope)
		r.Details = append(r.Details, line)
	}
	switch {
	case len(fails) > 0:
		r.Status, r.Reason = provider.Fail, strings.Join(fails, "; ")
	case len(warns) > 0:
		r.Status, r.Reason = provider.Warn, strings.Join(warns, "; ")
	default:
		r.Reason = "runner scope: " + strings.Join(summary, ", ")
	}
	r.Items, r.Steps = append(FactItems(provider.High, fails...), FactItems(provider.Medium, warns...)...), fixes
	if len(fixes) > 0 {
		r.Fix = strings.Join(fixes, "; ") + docsurl.Links(" (docs/github-apps.md, \"App permissions\")")
	}
	return r
}

// permTitle returns the name of a permission on the App settings page.
func permTitle(name string) string {
	switch name {
	case "administration":
		return "Repository permissions > Administration"
	case "organization_self_hosted_runners":
		return "Organization permissions > Self-hosted runners"
	}
	return name
}
