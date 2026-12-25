// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jobvm/cli/internal/github"
	"github.com/jobvm/cli/provider"
)

// unreadRepos collects the repositories that a check could not read. A
// check knows nothing about their jobs, so it must not say PASS.
type unreadRepos struct {
	texts []string // "OWNER/REPO: HTTP 404: Not Found"
	fixes []string // without duplicates
}

func (u *unreadRepos) add(repo string, err error) {
	u.texts = append(u.texts, repo+": "+strings.TrimPrefix(Trunc(err.Error(), 90), "github: "))
	if f := unreadFix(err); !slices.Contains(u.fixes, f) {
		u.fixes = append(u.fixes, f)
	}
}

// unreadFix tells what to do about a read error of a repository with the
// GitHub token of the CLI.
func unreadFix(err error) string {
	switch {
	case github.IsStatus(err, http.StatusNotFound):
		return "check the name in --repo, and that your GitHub token can read the repository (gh auth status)"
	case github.IsStatus(err, http.StatusUnauthorized):
		return "renew the GitHub token of the CLI: " + fixCLIToken
	case rateLimited(err):
		return "the GitHub token is at its rate limit: wait until its reset (gh api rate_limit)"
	case github.IsStatus(err, http.StatusForbidden):
		return `give your GitHub token the right "actions: read" on the repository`
	}
	return "GitHub did not answer as expected: run jobvm doctor --stage first-job again"
}

// rateLimited tells if GitHub refused a call because of a rate limit:
// HTTP 429, or HTTP 403 with a text about the limit.
func rateLimited(err error) bool {
	return github.IsStatus(err, http.StatusTooManyRequests) ||
		github.IsStatus(err, http.StatusForbidden) && strings.Contains(strings.ToLower(err.Error()), "rate limit")
}

// all tells if none of the n repositories was read.
func (u *unreadRepos) all(n int) bool { return len(u.texts) == n }

func (u *unreadRepos) reason() string {
	s := "cannot read " + u.texts[0]
	if n := len(u.texts) - 1; n > 0 {
		s += fmt.Sprintf(" (and %d more)", n)
	}
	return s
}

// result is the result of a check that read no repository.
func (u *unreadRepos) result() provider.Result {
	r := provider.Result{Status: provider.Warn, Reason: u.reason(), Fix: strings.Join(u.fixes, "; "),
		Impact: ImpactUnknown, Items: FactItems(provider.Medium, u.texts...), Steps: u.fixes}
	if len(u.texts) > 1 {
		r.Details, r.ReadErrors = u.texts, u.texts
	}
	return r
}

// addTo makes a result of the other repositories at least WARN.
func (u *unreadRepos) addTo(r *provider.Result) {
	if len(u.texts) == 0 {
		return
	}
	was := *r
	r.Status = Worse(r.Status, provider.Warn)
	r.Items = append(r.Items, FactItems(provider.Medium, u.texts...)...)
	r.Steps = append(slices.Clone(u.fixes), StepsOf(was)...)
	if r.Headline = headline(was.Reason); was.Status == provider.Pass {
		r.Headline, r.Impact = "Some repositories were not checked", ImpactUnknown
	}
	r.Reason = u.reason() + "; in the other repositories: " + r.Reason
	if len(u.texts) > 1 {
		r.Details = append(r.Details, u.texts...)
		r.ReadErrors = append(r.ReadErrors, u.texts...)
	}
	r.Fix = strings.Join(append(slices.Clone(u.fixes), nonEmpty(r.Fix)...), "; ")
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}
