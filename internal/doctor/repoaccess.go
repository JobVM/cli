// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/github"
	"github.com/jobvm/cli/provider"
)

// The check gh.repo-access: the App is installed on each repository of
// --repo. An App that is on the owner with "Only select repositories"
// gets no webhook of the other repositories, so their jobs wait and no
// other check sees them.
//
// Calls: one GET /repos/OWNER/REPO/installation for each --repo, and one
// GET /app/installations when a repository has no installation. The number
// of repositories of an owner does not count. The App JWT is sufficient:
// no App permission is necessary.
func (g *GitHubChecks) repoAccess(ctx context.Context) provider.Result {
	if len(g.Repos) == 0 {
		return provider.Result{Status: provider.Skip, Reason: "needs --repo", Fix: "add --repo owner/name"}
	}
	c, err := g.credential(ctx)
	if err != nil {
		return provider.Result{Status: provider.Skip, Reason: "cannot read the credential: " + Trunc(err.Error(), 120)}
	}
	if c.Kind != "app" {
		return provider.Result{Status: provider.Skip, Reason: "no GitHub App: a token install uses the repository webhook (gh.webhook)"}
	}
	a, err := g.app(c)
	if err != nil {
		return provider.Result{Status: provider.Skip, Reason: "App key: " + err.Error()}
	}
	jwt, err := a.JWT()
	if err != nil {
		return provider.Result{Status: provider.Skip, Reason: "App JWT: " + err.Error()}
	}
	var missing, suspended, unread, unreadFixes, reasons, fixes []string
	for _, repo := range g.Repos {
		var i struct {
			SuspendedAt *time.Time `json:"suspended_at"`
		}
		rp, rerr := repoAPIPath(repo)
		if rerr != nil {
			unread = append(unread, repo+": "+rerr.Error())
			continue
		}
		_, err := g.GH.Get(ctx, jwt, "/repos/"+rp+"/installation", &i)
		switch {
		case github.IsStatus(err, http.StatusNotFound):
			missing = append(missing, repo)
		case err != nil:
			unread = append(unread, repo+": "+Trunc(err.Error(), 80))
			if f := appReadFix(err); !slices.Contains(unreadFixes, f) {
				unreadFixes = append(unreadFixes, f)
			}
		case i.SuspendedAt != nil:
			suspended = append(suspended, repo)
		}
	}
	r := provider.Result{Status: provider.Pass}
	if len(missing) > 0 {
		r.Status = provider.Fail
		reasons = append(reasons, "the App is not installed on "+strings.Join(missing, ", ")+": GitHub sends no job of it to this install")
		fixes = append(fixes, g.missingFixes(ctx, jwt, missing)...)
	}
	if len(suspended) > 0 {
		r.Status = provider.Fail
		reasons = append(reasons, "the installation of "+strings.Join(suspended, ", ")+" is suspended: GitHub sends no job")
		fixes = append(fixes, "an owner opens the installation settings of the App on GitHub and selects Unsuspend")
	}
	if len(unread) > 0 {
		r.Status = Worse(r.Status, provider.Warn)
		reasons = append(reasons, "cannot ask GitHub about "+strings.Join(unread, ", "))
		fixes = append(fixes, unreadFixes...)
	}
	if len(reasons) == 0 {
		r.Reason = "the App is installed on each --repo: " + strings.Join(g.Repos, ", ")
		return r
	}
	r.Reason = strings.Join(reasons, "; ")
	r.Steps = fixes
	for _, x := range missing {
		r.Items = append(r.Items, provider.Item{Name: x, Problem: "The App is not installed on this repository.", Severity: provider.High})
	}
	for _, x := range suspended {
		r.Items = append(r.Items, provider.Item{Name: x, Problem: "The installation of the App is suspended.", Severity: provider.High})
	}
	r.Items = append(r.Items, FactItems(provider.Medium, unread...)...)
	r.Fix = strings.Join(fixes, "; ") + docsurl.Links(" (docs/troubleshooting.md)")
	return r
}

// appReadFix tells what to do when GitHub does not answer a call of the App.
func appReadFix(err error) string {
	switch {
	case rateLimited(err):
		return "GitHub limits the calls now: wait up to 1 hour, then run jobvm doctor --stage github again"
	case github.IsStatus(err, http.StatusUnauthorized):
		return fixAppAPI
	case github.IsStatus(err, http.StatusForbidden):
		return "GitHub refuses the App: check that the App is not suspended, and the IP allow list of the organization; then run jobvm doctor --stage github again"
	}
	return "GitHub did not answer as expected: no change is necessary; run jobvm doctor --stage github again later"
}

// missingFixes tells for each owner how the App gets the repositories.
func (g *GitHubChecks) missingFixes(ctx context.Context, jwt string, missing []string) []string {
	var inst []scopeInstall
	_, listErr := g.GH.Get(ctx, jwt, "/app/installations?per_page=100", &inst)
	var owners []string
	of := map[string][]string{}
	for _, repo := range missing {
		o, _, _ := strings.Cut(repo, "/")
		if of[o] == nil {
			owners = append(owners, o)
		}
		of[o] = append(of[o], repo)
	}
	var out []string
	for _, o := range owners {
		repos := strings.Join(of[o], ", ")
		n := slices.IndexFunc(inst, func(i scopeInstall) bool { return strings.EqualFold(i.Account.Login, o) })
		switch {
		case listErr != nil:
			out = append(out, "add "+repos+" in the installation settings of the App on GitHub")
		case n < 0:
			out = append(out, "install the App on "+o+" (gh.auth has the link)")
		case inst[n].RepositorySelection == "all":
			out = append(out, "check the name "+repos+" in --repo: the App has each repository of "+o)
		default:
			out = append(out, "check the name in --repo, then add "+repos+" at "+g.installLink(inst[n])+" (Repository access)")
		}
	}
	return out
}
