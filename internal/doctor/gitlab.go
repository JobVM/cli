// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The GitLab checks (preview, docs/gitlab.md): gitlab.api,
// gitlab.webhook, gitlab.protected, gitlab.tokens, gitlab.rotation and
// gitlab.retry-user.
// They belong to the stage github, the stage of the forge credential and
// the webhook. The CLI adds them only when the install has GitLab
// (cmd/jobvm/main.go). With GitLab off, the doctor output does not have
// them. A check that gets no GitLab setting (a direct call) gives SKIP.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jobvm/cli/internal/gitlab"
	"github.com/jobvm/cli/provider"
)

// GitLabChecks are the checks of the GitLab intake.
type GitLabChecks struct {
	Install *provider.Install
	HTTP    *http.Client // nil: the default of gitlab.Client
}

// Checks returns the GitLab checks.
func (g *GitLabChecks) Checks() []provider.Check {
	return []provider.Check{
		{ID: "gitlab.api", Title: "GitLab API token and projects (preview)", Run: g.api},
		{ID: "gitlab.webhook", Title: "GitLab job webhook points to the controller (preview)", Run: g.webhook},
		{ID: "gitlab.protected", Title: "GitLab runners take protected branches only (preview)", Run: g.protected},
		{ID: "gitlab.tokens", Title: "GitLab runner token secrets exist (preview)", Run: g.tokens},
		{ID: "gitlab.rotation", Title: "GitLab runner tokens rotate on a schedule (preview)", Run: g.rotation},
		{ID: "gitlab.retry-user", Title: "GitLab spot retry uses a bot user (preview)", Run: g.retryUser},
	}
}

// rotation is the check gitlab.rotation (TM-1 of
// the threat model). A runner token serves all jobs
// of its tag set. With launch on and no rotation, a stolen token works
// until a manual rotation. The check reads only the setting.
func (g *GitLabChecks) rotation(context.Context) provider.Result {
	s := g.setting()
	switch {
	case s == nil:
		return provider.Result{Status: provider.Skip, Reason: errGitLabOff.Error()}
	case !s.Launch:
		return provider.Result{Status: provider.Skip, Reason: "gitlab.launch is off: no VM gets a runner token"}
	case s.RotateDays <= 0:
		return provider.Result{Status: provider.Warn,
			Reason: "gitlab.rotate_days is 0: a runner token works until a manual rotation, and a stolen token can take the jobs of its tag set with their CI/CD variables",
			Fix:    "set gitlab.rotate_days (the default is 7) in Terraform and apply, or run jobvm setup gitlab --rotate --yes from time to time"}
	}
	return provider.Result{Status: provider.Pass, Reason: fmt.Sprintf("the maintain task gives each runner a new token after %d days", s.RotateDays)}
}

// retryUser is the check gitlab.retry-user (TM-8 of
// the threat model). With spot_retry on, the janitor retries a
// job with the API token, and GitLab probably makes the token user the
// user of the new job (UNCONFIRMED). The check reads GET /user: the user
// ID, the user name and the field bot. It never puts the token in the
// result.
func (g *GitLabChecks) retryUser(ctx context.Context) provider.Result {
	s := g.setting()
	switch {
	case s == nil:
		return provider.Result{Status: provider.Skip, Reason: errGitLabOff.Error()}
	case !s.SpotRetry:
		return provider.Result{Status: provider.Skip, Reason: "gitlab.spot_retry is off: the controller does not retry jobs with the API token"}
	}
	c, res := g.client(ctx)
	if res != nil {
		return *res
	}
	u, err := c.CurrentUser(ctx)
	if err != nil {
		return provider.Result{Status: provider.Fail, Reason: "cannot read the user of the API token (GET /user): " + short(err),
			Fix: "check that the token in the secret of gitlab.token_secret_id works and has the scope api"}
	}
	details := []string{fmt.Sprintf("token user %s (ID %d), bot %t", u.Username, u.ID, u.Bot)}
	if u.Bot {
		return provider.Result{Status: provider.Pass, Reason: "the API token user " + u.Username + " is a bot user: a retried job gets the role of the access token", Details: details}
	}
	return provider.Result{Status: provider.Warn,
		Reason:  "the API token user " + u.Username + " is a person, not a bot: a retried job can get the rights of that user, so the controller cancels a preempted job and does not retry it when that user did not start the job",
		Fix:     "make a group or project access token (a bot user with the scope api; the Maintainer role for a project, the Owner role for a group), store it in the secret of gitlab.token_secret_id, or set gitlab.spot_retry = false",
		Details: details}
}

// protected is the check gitlab.protected (design section 9.1, rule 2).
// With unprotected runners, a launch needs a project runner and a project
// that does not run fork pipelines (server/gitlab_launch.go,
// gitlabRules).
func (g *GitLabChecks) protected(ctx context.Context) provider.Result {
	s := g.setting()
	if s == nil {
		return provider.Result{Status: provider.Skip, Reason: errGitLabOff.Error()}
	}
	if !s.Unprotected {
		return provider.Result{Status: provider.Pass, Reason: "the controller protects each runner before it uses it (access_level ref_protected): jobs of protected branches and tags only"}
	}
	const fix = "set gitlab.unprotected_runners = false, or use gitlab.projects only and set ci_allow_fork_pipelines_to_run_in_parent_project = false and merge_pipelines_enabled = false on each project"
	if len(s.Groups) > 0 {
		return provider.Result{Status: provider.Fail, Fix: fix,
			Reason: "gitlab.unprotected_runners is true with gitlab.groups: a group runner takes the jobs of each project of the group, also of a fork merge request, so JobVM launches no VM for these jobs"}
	}
	c, res := g.client(ctx)
	if res != nil {
		return *res
	}
	var open []string
	for _, ref := range s.Projects {
		p, err := c.Project(ctx, ref)
		switch {
		case err != nil:
			open = append(open, "project "+ref+": "+short(err))
		case p.ForkPipelines == nil:
			open = append(open, "project "+ref+": the API token cannot see the setting (it needs the Maintainer role)")
		case *p.ForkPipelines:
			open = append(open, "project "+ref+": fork pipelines can run in the project")
		case p.MergedResults != nil && *p.MergedResults:
			open = append(open, "project "+ref+": merged results pipelines are on (merge_pipelines_enabled); GitLab does not use the fork setting for them")
		}
	}
	if len(open) > 0 {
		return provider.Result{Status: provider.Fail, Fix: fix, Details: open,
			Reason: fmt.Sprintf("gitlab.unprotected_runners is true, and %d of %d projects can run the pipeline of a fork merge request: JobVM launches no VM for the jobs of these projects", len(open), len(s.Projects))}
	}
	return provider.Result{Status: provider.Warn, Fix: "set gitlab.unprotected_runners = false when protected branches are enough",
		Reason: "gitlab.unprotected_runners is true: JobVM runners take the jobs of each branch of the projects; fork pipelines are off in each project"}
}

// tokens is the check gitlab.tokens: each JobVM runner of the install in
// GitLab has its token secret. The check reads the runner lists with the
// API token and the secret metadata; it never reads a token secret value.
func (g *GitLabChecks) tokens(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	s := g.setting()
	if s != nil && s.TokenSecretPrefix == "" {
		return provider.Result{Status: provider.Warn, Reason: "no token_secret_prefix: the controller keeps the runner tokens in memory only, and a new controller process resets them",
			Fix: "apply the Terraform module of this version: it sets the token secret prefix and the Secret Manager permissions"}
	}
	c, res := g.client(ctx)
	if res != nil {
		return *res
	}
	if s.TokenSecretHasValue == nil {
		return provider.Result{Status: provider.Skip, Reason: "no access to the secret metadata"}
	}
	cfg := &gitlab.Config{URL: s.URL, Projects: s.Projects, Groups: s.Groups, Install: s.Install, InstallID: s.InstallID, TokenSecretPrefix: s.TokenSecretPrefix}
	if cfg.Install == "" {
		cfg.Install = gitlab.DefaultInstall
	}
	targets, err := (&gitlab.Setup{Client: c, Cfg: cfg}).Targets(ctx)
	if err != nil {
		return provider.Result{Status: provider.Fail, Reason: "cannot read the GitLab projects: " + short(err),
			Fix: "correct gitlab.projects and gitlab.groups, and give the API token the scope read_api (the check gitlab.api tells more)"}
	}
	prefix := "jobvm-" + cfg.Install + "-"
	var details, missing, unknown []string
	found := 0
	for _, t := range targets {
		list, err := c.Runners(ctx, t.Type, t.Path)
		if err != nil {
			unknown = append(unknown, readErrs.Line(t.String()+": cannot list the runners: "+short(err)))
			continue
		}
		for _, r := range list {
			if !strings.HasPrefix(r.Description, prefix) {
				continue
			}
			found++
			id := gitlab.TokenSecretID(cfg.TokenSecretPrefix, gitlab.StoreKey(r.Description, t.Type, t.Path))
			ok, err := s.TokenSecretHasValue(ctx, id)
			switch {
			case err != nil:
				unknown = append(unknown, readErrs.Line(fmt.Sprintf("%s runner %s: cannot read the secret %s: %v", t, r.Description, id, err)))
			case ok:
				details = append(details, fmt.Sprintf("%s runner %s: secret %s", t, r.Description, id))
			default:
				missing = append(missing, fmt.Sprintf("%s runner %s: no secret %s with a value", t, r.Description, id))
			}
		}
	}
	switch {
	case len(missing) > 0:
		return provider.Result{Status: provider.Fail, Reason: fmt.Sprintf("%d of %d JobVM runners have no token secret", len(missing), found),
			Fix: "run jobvm setup gitlab --yes: the controller resets the token of each such runner and stores it", Details: append(missing, unknown...)}
	case len(unknown) > 0:
		return provider.Result{Status: provider.Warn, Reason: fmt.Sprintf("%d places or secrets not readable", len(unknown)), Details: append(unknown, details...),
			Fix: "for a secret, give your account roles/secretmanager.viewer; for a runner list, give the GitLab API token the role Owner or Maintainer. Then run jobvm doctor --only gitlab.tokens"}
	case found == 0:
		return provider.Result{Status: provider.Warn, Reason: "no JobVM runner in GitLab yet",
			Fix: "run jobvm setup gitlab, check the plan, then run it again with --yes"}
	}
	return provider.Result{Status: provider.Pass, Reason: fmt.Sprintf("%d JobVM runners, each with its token secret", found), Details: details}
}

func (g *GitLabChecks) setting() *provider.GitLabInstall {
	if g.Install == nil {
		return nil
	}
	return g.Install.GitLab
}

var errGitLabOff = errors.New("GitLab is off (Terraform gitlab = null)")

// client returns a client with the token of the controller. A nil
// Result means: go on.
func (g *GitLabChecks) client(ctx context.Context) (*gitlab.Client, *provider.Result) {
	s := g.setting()
	if s == nil {
		return nil, &provider.Result{Status: provider.Skip, Reason: errGitLabOff.Error()}
	}
	if s.URL == "" || len(s.Projects)+len(s.Groups) == 0 {
		return nil, &provider.Result{Status: provider.Fail, Reason: "JOBVM_GITLAB has no url or no projects and groups",
			Fix: "set gitlab.url and gitlab.projects or gitlab.groups in Terraform, then apply"}
	}
	if s.Token == nil {
		return nil, &provider.Result{Status: provider.Skip, Reason: "no access to the GitLab token secret (or --no-secret-access)"}
	}
	tok, err := s.Token(ctx)
	if err != nil {
		return nil, &provider.Result{Status: provider.Fail, Reason: "cannot read the GitLab token secret: " + err.Error(),
			Fix: "add a version with the token to the secret of gitlab.token_secret_id"}
	}
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return nil, &provider.Result{Status: provider.Fail, Reason: "the GitLab token secret is empty",
			Fix: "add a version with a GitLab access token (scope read_api) to the secret of gitlab.token_secret_id"}
	}
	return &gitlab.Client{BaseURL: s.URL, Token: gitlab.Token(tok), HTTP: g.HTTP}, nil
}

// signingMin is the first GitLab version with GA webhook signing.
var signingMin = [2]int{19, 1}

// versionAtLeast compares the major.minor part of a GitLab version.
func versionAtLeast(v string, min [2]int) (bool, bool) {
	parts := strings.SplitN(strings.TrimPrefix(v, "v"), ".", 3)
	if len(parts) < 2 {
		return false, false
	}
	maj, err1 := strconv.Atoi(parts[0])
	mnr, err2 := strconv.Atoi(strings.TrimRightFunc(parts[1], func(r rune) bool { return r < '0' || r > '9' }))
	if err1 != nil || err2 != nil {
		return false, false
	}
	return maj > min[0] || (maj == min[0] && mnr >= min[1]), true
}

func (g *GitLabChecks) api(ctx context.Context) provider.Result {
	c, res := g.client(ctx)
	if res != nil {
		return *res
	}
	s := g.setting()
	v, err := c.Version(ctx)
	if err != nil {
		var e *gitlab.APIError
		if errors.As(err, &e) && (e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden) {
			return provider.Result{Status: provider.Fail, Reason: fmt.Sprintf("GitLab refused the token (%d)", e.Status),
				Fix: "make a new group or project access token with the scope read_api and add it to the token secret"}
		}
		return provider.Result{Status: provider.Fail, Reason: "cannot reach the GitLab API at " + c.Web() + ": " + err.Error(),
			Fix: "check gitlab.url, and that this machine reaches " + c.Web() + "/api/v4/version; then run jobvm doctor --only gitlab.api"}
	}
	var details, bad []string
	for _, p := range s.Projects {
		if pr, err := c.Project(ctx, p); err != nil {
			bad = append(bad, "project "+p+": "+short(err))
		} else {
			details = append(details, fmt.Sprintf("project %s (ID %d): readable", pr.PathWithNamespace, pr.ID))
		}
	}
	for _, gr := range s.Groups {
		if x, err := c.Group(ctx, gr); err != nil {
			bad = append(bad, "group "+gr+": "+short(err))
		} else {
			details = append(details, fmt.Sprintf("group %s (ID %d): readable", x.FullPath, x.ID))
		}
	}
	if len(bad) > 0 {
		return provider.Result{Status: provider.Fail, Reason: fmt.Sprintf("the token cannot read %d of %d projects and groups", len(bad), len(s.Projects)+len(s.Groups)),
			Fix: "give the token access to each project and group (Reporter role or more), or fix the names in gitlab.projects and gitlab.groups", Details: append(bad, details...)}
	}
	reason := fmt.Sprintf("GitLab %s at %s; %d projects and %d groups readable (preview: no launch yet)", v.Version, c.Web(), len(s.Projects), len(s.Groups))
	if ok, known := versionAtLeast(v.Version, signingMin); known && !ok {
		return provider.Result{Status: provider.Warn, Reason: reason + "; this GitLab cannot sign webhooks (19.1 or later)",
			Fix: "the repair poll is the only intake; upgrade GitLab to 19.1 or later for the signed webhook", Details: details}
	}
	return provider.Result{Status: provider.Pass, Reason: reason, Details: details}
}

func short(err error) string {
	var e *gitlab.APIError
	if errors.As(err, &e) {
		return fmt.Sprintf("%d %s", e.Status, e.Message)
	}
	return err.Error()
}

// hookURLs returns the webhook URLs that reach the controller.
func (g *GitLabChecks) hookURLs() []string {
	var out []string
	for _, u := range append([]string{g.Install.ControllerURL}, g.Install.ServiceURLs...) {
		if u = strings.TrimRight(u, "/"); u != "" {
			out = append(out, u+"/webhook/gitlab")
		}
	}
	return out
}

func (g *GitLabChecks) webhook(ctx context.Context) (out provider.Result) {
	var readErrs provider.ReadErrors
	defer func() { out.ReadErrors = append(out.ReadErrors, readErrs...) }()
	s := g.setting()
	if s != nil && !s.WebhookSecret {
		return provider.Result{Status: provider.Warn, Reason: "no webhook signing token: the repair poll is the only intake (slower starts)",
			Fix: "make a webhook with Job events and a signing token (GitLab 19.1 or later), store the token in a secret, and set gitlab.webhook_secret_id"}
	}
	c, res := g.client(ctx)
	if res != nil {
		return *res
	}
	urls := g.hookURLs()
	if len(urls) == 0 {
		return provider.Result{Status: provider.Skip, Reason: "the controller URL is not known"}
	}
	match := func(hs []gitlab.Hook) (found, disabled bool) {
		for _, h := range hs {
			for _, u := range urls {
				if strings.EqualFold(strings.TrimRight(h.URL, "/"), u) && h.JobEvents {
					if h.AlertStatus == "disabled" || h.AlertStatus == "temporarily_disabled" {
						disabled = true
						continue
					}
					found = true
				}
			}
		}
		return found, disabled
	}
	var ok, missing, off, unknown []string
	check := func(kind, ref string, list func(context.Context, string) ([]gitlab.Hook, error)) {
		hs, err := list(ctx, ref)
		if err != nil {
			unknown = append(unknown, kind+" "+ref+": "+short(err))
			return
		}
		switch f, d := match(hs); {
		case f:
			ok = append(ok, kind+" "+ref)
		case d:
			off = append(off, kind+" "+ref)
		default:
			missing = append(missing, kind+" "+ref)
		}
	}
	for _, gr := range s.Groups {
		check("group", gr, c.GroupHooks)
	}
	for _, p := range s.Projects {
		// A group webhook covers the projects of the group.
		if inGroups(p, s.Groups) {
			continue
		}
		check("project", p, c.ProjectHooks)
	}
	details := []string{"want a webhook to " + urls[0] + " with Job events; the check cannot see the signing token"}
	for _, x := range ok {
		details = append(details, x+": webhook found")
	}
	for _, x := range unknown {
		details = append(details, readErrs.Line(x+": cannot read the webhooks (Maintainer role for a project, Owner for a group)"))
	}
	switch {
	case len(missing) > 0:
		return provider.Result{Status: provider.Fail, Reason: "no job webhook to the controller in " + strings.Join(missing, ", "),
			Fix: "add a webhook with the URL " + urls[0] + ", the trigger Job events and the signing token of gitlab.webhook_secret_id", Details: details}
	case len(off) > 0:
		return provider.Result{Status: provider.Warn, Reason: "GitLab disabled the webhook in " + strings.Join(off, ", ") + " after failed deliveries",
			Fix: "open the webhook in GitLab, check the recent events, and enable it again", Details: details}
	case len(ok) == 0:
		return provider.Result{Status: provider.Skip, Reason: "cannot read any webhook list with the token", Details: details}
	case len(unknown) > 0:
		return provider.Result{Status: provider.Warn, Reason: fmt.Sprintf("webhook found in %d places; %d not readable", len(ok), len(unknown)), Details: details,
			Fix: "give the token of gitlab.token_secret_id the role Maintainer in each project and Owner in each group, or check the webhook there by hand (Settings > Webhooks)"}
	}
	return provider.Result{Status: provider.Pass, Reason: fmt.Sprintf("job webhook to the controller in %d places", len(ok)), Details: details}
}

// inGroups tells if a project path is in one of the groups. A numeric
// project ID is never in a group here (the path is not known).
func inGroups(p string, groups []string) bool {
	for _, g := range groups {
		if strings.HasPrefix(strings.ToLower(p), strings.ToLower(strings.Trim(g, "/"))+"/") {
			return true
		}
	}
	return false
}
