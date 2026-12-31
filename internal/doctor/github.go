// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/textcut"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/github"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/runnerscope"
	"github.com/jobvm/cli/internal/setup"
	"github.com/jobvm/cli/provider"
)

// GH is a small read-only GitHub REST client for the checks.
type GH struct {
	BaseURL string // https://api.github.com when empty
	// WebURL is the web base URL for the links in the results (App
	// settings, installations). Empty: github.WebFromAPI(BaseURL).
	WebURL string
	HTTP   *http.Client
}

// NewGH returns the client for a GitHub host (github_host, docs/ghes.md).
// apiOverride (GITHUB_API_URL) replaces the API URL of the host when it
// is not empty.
func NewGH(h github.Host, apiOverride string) *GH {
	g := &GH{WebURL: h.Web()}
	if !h.IsDotcom() {
		g.BaseURL = h.API()
	}
	if apiOverride != "" {
		g.BaseURL = apiOverride
	}
	return g
}

// WebURLOrDefault returns the web base URL without a trailing slash. A
// nil client gives https://github.com.
func (g *GH) WebURLOrDefault() string {
	if g == nil {
		return "https://github.com"
	}
	if g.WebURL != "" {
		return strings.TrimRight(g.WebURL, "/")
	}
	return github.WebFromAPI(g.BaseURL)
}

// Get calls GET path with the token and decodes the JSON answer into out.
// It returns the response headers. A non-2xx answer is a *github.APIError.
func (g *GH) Get(ctx context.Context, token, path string, out any) (http.Header, error) {
	h, data, err := g.do(ctx, http.MethodGet, token, path, nil, 8<<20)
	if err != nil {
		return h, err
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return h, fmt.Errorf("github: %s: %w", path, err)
		}
	}
	return h, nil
}

// do sends one request with the token (none when empty) and an optional
// JSON body. It reads at most limit bytes of the answer. A non-2xx answer
// is a *github.APIError.
func (g *GH) do(ctx context.Context, method, token, path string, in any, limit int64) (http.Header, []byte, error) {
	base := g.BaseURL
	if base == "" {
		base = "https://api.github.com"
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, body)
	if err != nil {
		return nil, nil, err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "jobvm-cli")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := g.HTTP
	if hc == nil {
		hc = &http.Client{
			Timeout: 30 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 10 {
					return errors.New("stopped after 10 redirects")
				}
				if strings.EqualFold(via[0].URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
					return errors.New("refusing redirect downgrade from https to " + req.URL.Scheme)
				}
				if !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
					req.Header.Del("Authorization")
				}
				return nil
			},
		}
	}
	progress.Say(ctx, "asks GitHub")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		return resp.Header, nil, &github.APIError{Status: resp.StatusCode, Message: e.Message}
	}
	return resp.Header, data, nil
}

// GitHubChecks are the provider-neutral checks. CLIToken is the operator's
// token (GITHUB_TOKEN or `gh auth token`). It reads repository hooks and jobs.
type GitHubChecks struct {
	GH       *GH
	CLIToken string
	Install  *provider.Install
	Env      string   // --env: the env when Install.Env is not known
	Repos    []string // owner/name
	Jobs     int      // jobs to sample for start latency
	Now      func() time.Time
	// CLIHost is the GitHub Enterprise Server host of the CLI calls.
	// Empty for github.com.
	CLIHost string
	// JobWhys reads the reason of jobs that wait, from the lines of the
	// controller (gcpdoctor.JobWhys). Nil: gh.stuck gives no reason.
	JobWhys func(ctx context.Context, since time.Time, ids []int64) (map[int64]events.Why, error)
}

func (g *GitHubChecks) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// Checks returns the GitHub checks.
func (g *GitHubChecks) Checks() []provider.Check {
	return []provider.Check{
		{ID: "gh.cli-token", Title: "GitHub token of this CLI", Run: g.cliToken},
		{ID: "gh.host", Title: "GitHub host and version", Run: g.hostCheck},
		{ID: "gh.auth", Title: "Controller GitHub credentials", Run: g.auth},
		{ID: "gh.checks-permission", Title: `App permission "checks: write"`, Run: g.checksPermission},
		{ID: "gh.workflow-run-event", Title: "App event workflow_run (run records of the insights data)", Run: g.workflowRunEvent},
		{ID: "gh.runner-scope", Title: "Runner scope and runner permission of each owner", Run: g.runnerScopes},
		{ID: "gh.repo-access", Title: "The App is installed on each --repo", Run: g.repoAccess},
		{ID: "gh.webhook", Title: "Webhook points to the controller", Run: g.webhook},
		{ID: "gh.deliveries", Title: "Recent webhook deliveries", Run: g.deliveries},
		{ID: "gh.latency", Title: "Queue-to-start time of recent jobs", Run: g.latency},
		{ID: "gh.stuck", Title: "Jobs queued for too long", Run: g.stuck},
	}
}

func scopes(h http.Header) []string {
	var out []string
	for _, s := range strings.Split(h.Get("X-OAuth-Scopes"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func (g *GitHubChecks) cliToken(ctx context.Context) provider.Result {
	if g.CLIToken == "" {
		if g.CLIHost != "" {
			return provider.Result{Status: provider.Skip, Reason: "no token for " + g.CLIHost,
				Fix: fmt.Sprintf("run gh auth login --hostname %[1]s, or set JOBVM_GITHUB_HOST=%[1]s and export GH_ENTERPRISE_TOKEN. "+
					"The CLI sends a token variable only to a host that you set: JOBVM_GITHUB_HOST, GITHUB_API_URL or github_host in the main.tf of --tf", g.CLIHost)}
		}
		return provider.Result{Status: provider.Skip, Reason: "no GITHUB_TOKEN and no gh login",
			Fix: "export GITHUB_TOKEN or run gh auth login"}
	}
	var u struct {
		Login string `json:"login"`
	}
	h, err := g.GH.Get(ctx, g.CLIToken, "/user", &u)
	if err != nil {
		return provider.Result{Status: provider.Fail, Reason: "GET /user: " + err.Error(), Fix: "renew the token"}
	}
	sc := scopes(h)
	r := provider.Result{Status: provider.Pass, Reason: fmt.Sprintf("%s, scopes: %s", u.Login, strings.Join(sc, " "))}
	if len(sc) == 0 {
		r.Reason = u.Login + ", fine-grained token (scopes not shown)"
	} else if !slices.Contains(sc, "repo") && !slices.Contains(sc, "admin:repo_hook") && !slices.Contains(sc, "read:repo_hook") {
		r.Status = provider.Warn
		r.Fix = "add the repo or read:repo_hook scope to read webhooks"
	}
	return r
}

// appPerms returns the App permissions that the install needs
// (internal/setup/permissions.go). The doctor knows the runner scope, not
// the scale set URLs: a scale set for one repository in an "org" install
// also needs "administration: write". With runner_scope "auto",
// accountTypes are the account types of the owners ("Organization" or
// "User"): each owner adds the runner permission of its scope. Without a
// type, "auto" wants both.
func (g *GitHubChecks) appPerms(accountTypes []string) setup.PermOptions {
	o := setup.ScopeOptions(g.appScope(), nil)
	if !o.Auto || len(accountTypes) == 0 {
		return o
	}
	out := o
	out.Auto = false
	for _, t := range accountTypes {
		r := o.ForAccount(t)
		out.RepoRunners = out.RepoRunners || r.RepoRunners
		out.OrgRunners = out.OrgRunners || r.OrgRunners
	}
	return out
}

// appScope returns the runner scope of the install: "repo", "org" or
// "auto" ("repo" when not known).
func (g *GitHubChecks) appScope() string {
	if g.Install != nil {
		return runnerscope.Normalize(g.Install.RunnerScope)
	}
	return runnerscope.Repo
}

// ownerTypes returns the account type ("Organization" or "User") of each
// allowed owner that GET /users/NAME tells. An owner that GitHub does not
// tell is not in the map.
func (g *GitHubChecks) ownerTypes(ctx context.Context, token string) map[string]string {
	out := map[string]string{}
	if g.Install == nil {
		return out
	}
	for _, o := range g.Install.Owners {
		var u struct {
			Type string `json:"type"`
		}
		if _, err := g.GH.Get(ctx, token, "/users/"+url.PathEscape(o), &u); err == nil && u.Type != "" {
			out[o] = u.Type
		}
	}
	return out
}

// appSettingsLink returns the permission page of the App.
func appSettingsLink(web, slug, ownerLogin, ownerType string) string {
	if ownerType == "Organization" {
		return web + "/organizations/" + url.PathEscape(ownerLogin) + "/settings/apps/" + url.PathEscape(slug) + "/permissions"
	}
	return web + "/settings/apps/" + url.PathEscape(slug) + "/permissions"
}

func permOK(have, want string) bool {
	return have == want || (want == "read" && have == "write")
}

func (g *GitHubChecks) credential(ctx context.Context) (provider.Credential, error) {
	if g.Install == nil || g.Install.GitHubCredential == nil {
		return provider.Credential{}, fmt.Errorf("credential source unknown")
	}
	return g.Install.GitHubCredential(ctx)
}

func (g *GitHubChecks) app(c provider.Credential) (*github.App, error) {
	key, err := github.ParsePrivateKey(c.PrivateKey)
	if err != nil {
		return nil, err
	}
	return &github.App{AppID: c.AppID, Key: key, BaseURL: g.GH.BaseURL, HTTP: g.GH.HTTP, Now: g.Now}, nil
}

func (g *GitHubChecks) auth(ctx context.Context) provider.Result {
	c, err := g.credential(ctx)
	if err != nil {
		return provider.Result{Status: provider.Skip, Reason: "cannot read the credential: " + Trunc(err.Error(), 120),
			Fix: "run with an identity that can access the secret, or ignore"}
	}
	switch c.Kind {
	case "token":
		return g.authToken(ctx, c)
	case "app":
		return g.authApp(ctx, c)
	default:
		return provider.Result{Status: provider.Fail, Reason: "no GitHub credential (" + c.Source + ")",
			Fix: docsurl.Links("finish the GitHub App setup: open the setup_url output in a browser (the token is valid for 24 h; docs/github-apps.md tells how to make a new one), or add a token version")}
	}
}

func (g *GitHubChecks) authToken(ctx context.Context, c provider.Credential) provider.Result {
	var rl struct {
		Resources struct {
			Core struct {
				Limit     int `json:"limit"`
				Remaining int `json:"remaining"`
			} `json:"core"`
		} `json:"resources"`
	}
	h, err := g.GH.Get(ctx, c.Token, "/rate_limit", &rl)
	if err != nil {
		return provider.Result{Status: provider.Fail, Reason: "token from " + c.Source + " fails: " + Trunc(err.Error(), 80),
			Fix: "add a valid token as a new secret version, or use a GitHub App"}
	}
	sc := scopes(h)
	r := provider.Result{Status: provider.Pass,
		Reason:  fmt.Sprintf("token works, %d/%d calls left", rl.Resources.Core.Remaining, rl.Resources.Core.Limit),
		Details: []string{"scopes: " + strings.Join(sc, " ")}}
	if len(sc) == 0 {
		r.Details = []string{"fine-grained token: scopes not shown"}
		return r
	}
	need, scope := "repo", "repo"
	switch g.appScope() {
	case runnerscope.Org:
		need, scope = "admin:org", "org"
	case runnerscope.Auto:
		// Organization runners for an organization owner.
		for _, t := range g.ownerTypes(ctx, c.Token) {
			if runnerscope.ForAccount(t) == runnerscope.Org {
				need, scope = "admin:org", "org"
			}
		}
	}
	if !slices.Contains(sc, need) {
		r.Status = provider.Warn
		r.Reason = "token works but has no " + need + " scope"
		r.Fix = "create a token with the " + need + " scope (needed for " + scope + " runners)"
	}
	return r
}

func (g *GitHubChecks) authApp(ctx context.Context, c provider.Credential) provider.Result {
	a, err := g.app(c)
	if err != nil {
		return provider.Result{Status: provider.Fail, Reason: "App key: " + err.Error(), Fix: "store a valid PEM key"}
	}
	jwt, err := a.JWT()
	if err != nil {
		return provider.Result{Status: provider.Fail, Reason: "App JWT: " + err.Error(), Fix: "store a valid PEM key"}
	}
	var info struct {
		Slug  string `json:"slug"`
		Owner struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"owner"`
		Permissions map[string]string `json:"permissions"`
		Events      []string          `json:"events"`
	}
	if _, err := g.GH.Get(ctx, jwt, "/app", &info); err != nil {
		return provider.Result{Status: provider.Fail, Reason: "GET /app: " + Trunc(err.Error(), 80),
			Fix: "check the App ID and the private key"}
	}
	var inst []struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"account"`
	}
	if _, err := g.GH.Get(ctx, jwt, "/app/installations?per_page=100", &inst); err != nil {
		return provider.Result{Status: provider.Fail, Reason: "GET /app/installations: " + Trunc(err.Error(), 80), Fix: fixAppAPI}
	}
	r := provider.Result{Status: provider.Pass, Reason: fmt.Sprintf("App %s, %d installations", info.Slug, len(inst))}
	// Each permission that the install needs. A missing permission of
	// the runners or the jobs is a FAIL; "contents: read" is a WARN (some
	// features stop). "checks: write" has its own check
	// (gh.checks-permission), and the event workflow_run too
	// (gh.workflow-run-event).
	// runner_scope "auto": the scope of each installation account. An
	// App without installations: the account of the App.
	var types, autoFor []string
	for _, i := range inst {
		if i.Account.Type != "" {
			types = append(types, i.Account.Type)
			autoFor = append(autoFor, i.Account.Login)
		}
	}
	if len(types) == 0 && info.Owner.Type != "" {
		types, autoFor = []string{info.Owner.Type}, []string{info.Owner.Login}
	}
	opts := g.appPerms(types)
	var missing, why, optional []string
	for _, p := range setup.AppPermissions {
		if p.Name == "checks" || !opts.Wants(p) || permOK(info.Permissions[p.Name], p.Level) {
			continue
		}
		if p.Need == setup.NeedRepoFiles {
			optional = append(optional, p.Name+": "+p.Level+" (needed for "+p.Why+")")
			continue
		}
		missing = append(missing, p.Name+":"+p.Level)
		why = append(why, p.Name+": "+p.Level+" is needed for "+p.Why)
	}
	if !slices.Contains(info.Events, "workflow_job") {
		missing = append(missing, "event workflow_job")
		why = append(why, "event workflow_job: the webhook that starts a VM for each queued job")
	}
	var accounts []string
	for _, i := range inst {
		accounts = append(accounts, i.Account.Login)
	}
	r.Details = append(r.Details, "installed on: "+strings.Join(accounts, " "))
	// A permission that the scope does not need: tell it, do not fail.
	forWhom := ""
	if g.appScope() == runnerscope.Auto && len(autoFor) > 0 {
		forWhom = " for " + strings.Join(autoFor, ", ")
	}
	for _, p := range setup.AppPermissions {
		if !opts.Wants(p) && info.Permissions[p.Name] != "" {
			r.Details = append(r.Details, fmt.Sprintf("the App has %s: %s, which runner_scope %q does not need%s (unless a scale set needs it); you can remove it at %s",
				p.Name, info.Permissions[p.Name], g.appScope(), forWhom, appSettingsLink(g.web(), info.Slug, info.Owner.Login, info.Owner.Type)))
		}
	}
	link := appSettingsLink(g.web(), info.Slug, info.Owner.Login, info.Owner.Type)
	if len(missing) > 0 {
		r.Status = provider.Fail
		r.Reason = "App lacks " + strings.Join(missing, ", ")
		r.Fix = "add them at " + link + docsurl.Links(", then an owner of each installation accepts them (docs/github-apps.md, \"App permissions\")")
		r.Details = append(why, r.Details...)
	}
	if r.Status == provider.Pass && len(optional) > 0 {
		r.Status = provider.Warn
		r.Reason = "App has no " + strings.Join(optional, ", ")
		r.Fix = "to use these features, add the permission at " + link + " and accept it on each installation; else ignore this line"
	}
	// Without an installation, GitHub sends no job to JobVM: the jobs stay
	// queued. This is a FAIL, so that the github stage has ok=false and
	// next_step does not send the user to the first job.
	if r.Status != provider.Fail {
		installURL := g.web() + "/apps/" + url.PathEscape(info.Slug) + "/installations/new"
		fail := func(reason, fix string) {
			if r.Status == provider.Warn {
				r.Details = append(r.Details, "also: "+r.Reason+" (fix: "+r.Fix+")")
			}
			r.Status, r.Reason, r.Fix = provider.Fail, reason, fix
		}
		if len(inst) == 0 {
			fail("App "+info.Slug+" has no installations: GitHub sends no job to JobVM",
				"install the App on a repository: open "+installURL+", select the owner, select \"Only select repositories\", select a repository that uses jobvm labels, click Install. Then run the checks again")
		} else if g.Install != nil {
			var none []string
			for _, o := range g.Install.Owners {
				if !slices.ContainsFunc(accounts, func(a string) bool { return strings.EqualFold(a, o) }) {
					none = append(none, o)
				}
			}
			if len(none) > 0 {
				o := strings.Join(none, ", ")
				fail("App is not installed on allowed owner "+o+": GitHub sends no job of "+o+" to JobVM",
					"open "+installURL+", select "+o+docsurl.Links(" and the repositories, click Install. Then run the checks again. A private App installs only on the account that owns it (docs/github-apps.md)"))
				r.Headline = "The GitHub App is not installed for " + o
				if len(none) < len(g.Install.Owners) {
					r.Impact = "Jobs of " + o + " do not start. Owners with the App are not affected."
				}
			}
		}
	}
	return r
}

// workflowRunEvent tells if the App gets the workflow_run webhook. The
// App manifest asks for it; GitHub does not add an event to an App that
// exists. The jobs run without it, but the events run.state and run.paths
// are missing: a WARN. It is a check of its own, so that a FAIL of
// gh.auth does not hide it.
func (g *GitHubChecks) workflowRunEvent(ctx context.Context) provider.Result {
	skip := func(reason string) provider.Result {
		return provider.Result{Status: provider.Skip, Reason: reason}
	}
	c, err := g.credential(ctx)
	switch {
	case err != nil:
		return skip("cannot read the credential: " + Trunc(err.Error(), 120))
	case c.AppPending:
		return skip("the GitHub App setup is not done (gh.auth)")
	case c.Kind == "none":
		return skip("no GitHub credential (gh.auth)")
	case c.Kind != "app":
		return skip("the credential is a " + c.Kind + ", not a GitHub App")
	}
	a, err := g.app(c)
	if err != nil {
		return skip("App key: " + err.Error())
	}
	jwt, err := a.JWT()
	if err != nil {
		return skip("App JWT: " + err.Error())
	}
	var info struct {
		Slug  string `json:"slug"`
		Owner struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"owner"`
		Events []string `json:"events"`
	}
	if _, err := g.GH.Get(ctx, jwt, "/app", &info); err != nil {
		return skip("GET /app: " + Trunc(err.Error(), 80))
	}
	if slices.Contains(info.Events, "workflow_run") {
		return provider.Result{Status: provider.Pass, Reason: "App " + info.Slug + " has the event workflow_run"}
	}
	return provider.Result{Status: provider.Warn,
		Headline: "The GitHub App does not send the results of workflow runs",
		Reason:   "App " + info.Slug + " has no event workflow_run: the insights view run_paths is empty, run_facts has no conclusion and no run times, and the optimizer rule path_filter finds nothing",
		Fix: `under "Subscribe to events", select "Workflow run" and save: ` + appSettingsLink(g.web(), info.Slug, info.Owner.Login, info.Owner.Type) +
			docsurl.Links(" (docs/github-apps.md)"),
		Details: []string{"the jobs run without this event", "the data starts with the next workflow run; GitHub does not send the old runs"}}
}

// checksPermission tells if the App and each installation have
// "checks: write". The controller needs it for the failed check run of a
// job that got no runner (server/provisionfail.go). The App manifest
// asks for it; an App made before has no such permission. A missing
// permission is a WARN: the rest of JobVM works without it.
func (g *GitHubChecks) checksPermission(ctx context.Context) provider.Result {
	c, err := g.credential(ctx)
	if err != nil {
		return provider.Result{Status: provider.Skip, Reason: "cannot read the credential: " + Trunc(err.Error(), 120)}
	}
	if c.AppPending {
		return provider.Result{Status: provider.Skip, Reason: "the GitHub App setup is not done (gh.auth); no check runs"}
	}
	if c.Kind == "none" {
		return provider.Result{Status: provider.Skip, Reason: "no GitHub credential (gh.auth); no check runs"}
	}
	if c.Kind != "app" {
		return provider.Result{Status: provider.Skip, Reason: "the credential is a " + c.Kind + ", not a GitHub App; no check runs"}
	}
	a, err := g.app(c)
	if err != nil {
		return provider.Result{Status: provider.Skip, Reason: "App key: " + err.Error()}
	}
	jwt, err := a.JWT()
	if err != nil {
		return provider.Result{Status: provider.Skip, Reason: "App JWT: " + err.Error()}
	}
	var info struct {
		Slug  string `json:"slug"`
		Owner struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"owner"`
		Permissions map[string]string `json:"permissions"`
	}
	if _, err := g.GH.Get(ctx, jwt, "/app", &info); err != nil {
		return provider.Result{Status: provider.Skip, Reason: "GET /app: " + Trunc(err.Error(), 80)}
	}
	if !permOK(info.Permissions["checks"], "write") {
		link := g.web() + "/settings/apps/" + url.PathEscape(info.Slug) + "/permissions"
		if info.Owner.Type == "Organization" {
			link = g.web() + "/organizations/" + url.PathEscape(info.Owner.Login) + "/settings/apps/" + url.PathEscape(info.Slug) + "/permissions"
		}
		return provider.Result{Status: provider.Warn,
			Headline: "The GitHub App cannot write checks on commits",
			Reason:   `App ` + info.Slug + ` has no "checks: write": a job with no runner gets no failed check run on its commit`,
			Fix:      `set "Repository permissions > Checks" to "Read and write" at ` + link + `, then accept it on each installation`,
			Details:  []string{docsurl.Links("docs/github-apps.md, section \"Permission: checks\"")}}
	}
	var inst []struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
		} `json:"account"`
		TargetType  string            `json:"target_type"`
		Permissions map[string]string `json:"permissions"`
	}
	if _, err := g.GH.Get(ctx, jwt, "/app/installations?per_page=100", &inst); err != nil {
		return provider.Result{Status: provider.Skip, Reason: "GET /app/installations: " + Trunc(err.Error(), 80)}
	}
	var details []string
	for _, i := range inst {
		if permOK(i.Permissions["checks"], "write") {
			continue
		}
		link := g.web() + fmt.Sprintf("/settings/installations/%d", i.ID)
		if i.TargetType == "Organization" {
			link = g.web() + fmt.Sprintf("/organizations/%s/settings/installations/%d", url.PathEscape(i.Account.Login), i.ID)
		}
		details = append(details, i.Account.Login+": "+link)
	}
	if len(details) > 0 {
		return provider.Result{Status: provider.Warn,
			Reason:  fmt.Sprintf(`%d of %d installations did not accept "checks: write"`, len(details), len(inst)),
			Fix:     "an owner of each account opens the link and accepts the new permission (once)",
			Details: details}
	}
	return provider.Result{Status: provider.Pass, Reason: fmt.Sprintf(`App %s and its %d installations have "checks: write"`, info.Slug, len(inst))}
}

type hook struct {
	ID     int64    `json:"id"`
	Active bool     `json:"active"`
	Events []string `json:"events"`
	Config struct {
		URL string `json:"url"`
	} `json:"config"`
}

func (g *GitHubChecks) webhookURL() string {
	if g.Install == nil || g.Install.ControllerURL == "" {
		return ""
	}
	return strings.TrimRight(g.Install.ControllerURL, "/") + "/webhook"
}

func (g *GitHubChecks) urlMatches(u string) bool {
	u = strings.TrimRight(u, "/")
	if g.Install == nil {
		return false
	}
	for _, base := range append([]string{g.Install.ControllerURL}, g.Install.ServiceURLs...) {
		if base != "" && strings.EqualFold(u, strings.TrimRight(base, "/")+"/webhook") {
			return true
		}
	}
	return false
}

// repoAPIPath validates "owner/name" and returns its escaped API path segment.
func repoAPIPath(repo string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("bad repository %q", repo)
	}
	for _, seg := range []string{owner, name} {
		if seg == "." || seg == ".." || strings.ContainsAny(seg, "?#\\") {
			return "", fmt.Errorf("bad repository %q", repo)
		}
	}
	return url.PathEscape(owner) + "/" + url.PathEscape(name), nil
}

// hookTargets returns the hook list paths to look at: each repository, and
// each owner for organization runners.
func (g *GitHubChecks) hookTargets(ctx context.Context) []string {
	var out []string
	for _, r := range g.Repos {
		rp, err := repoAPIPath(r)
		if err != nil {
			continue
		}
		out = append(out, "/repos/"+rp)
	}
	switch g.appScope() {
	case runnerscope.Org:
		for _, o := range g.Install.Owners {
			out = append(out, "/orgs/"+url.PathEscape(o))
		}
	case runnerscope.Auto:
		// Only an organization owner has organization runners.
		if g.CLIToken == "" {
			break
		}
		types := g.ownerTypes(ctx, g.CLIToken)
		for _, o := range g.Install.Owners {
			if types[o] == "Organization" {
				out = append(out, "/orgs/"+url.PathEscape(o))
			}
		}
	}
	return out
}

func (g *GitHubChecks) webhook(ctx context.Context) provider.Result {
	want := g.webhookURL()
	if want == "" {
		return provider.Result{Status: provider.Skip, Reason: "controller URL unknown"}
	}
	c, cerr := g.credential(ctx)
	if cerr == nil && c.AppPending {
		// An App install gets the webhooks of the App. A repository hook
		// is for token mode only, so its absence is no failure here.
		return provider.Result{Status: provider.Skip, Reason: "the GitHub App setup is not done: an App install uses the App webhook, not a repository hook",
			Fix: "finish the App setup (gh.auth), then run the github stage again"}
	}
	if cerr == nil && c.Kind == "app" {
		a, err := g.app(c)
		if err != nil {
			return provider.Result{Status: provider.Fail, Reason: "App key: " + err.Error(), Fix: "store a valid PEM key"}
		}
		jwt, err := a.JWT()
		if err != nil {
			return provider.Result{Status: provider.Fail, Reason: "App JWT: " + err.Error(), Fix: "check the App ID and PEM key"}
		}
		var cfg struct {
			URL string `json:"url"`
		}
		if _, err := g.GH.Get(ctx, jwt, "/app/hook/config", &cfg); err != nil {
			return provider.Result{Status: provider.Fail, Reason: "GET /app/hook/config: " + Trunc(err.Error(), 80), Fix: fixAppAPI}
		}
		if !g.urlMatches(cfg.URL) {
			return provider.Result{Status: provider.Fail, Reason: "App webhook URL is " + cfg.URL,
				Fix: "set the App webhook URL to " + want}
		}
		return provider.Result{Status: provider.Pass, Reason: "App webhook -> " + want}
	}
	targets := g.hookTargets(ctx)
	if len(targets) == 0 {
		return provider.Result{Status: provider.Skip, Reason: "no --repo given (token mode uses repo webhooks)",
			Fix: "add --repo owner/name"}
	}
	if g.CLIToken == "" {
		return provider.Result{Status: provider.Skip, Reason: "no GitHub token for the CLI", Fix: fixCLIToken}
	}
	res := provider.Result{Status: provider.Pass}
	ok := 0
	for _, t := range targets {
		var hooks []hook
		if _, err := g.GH.Get(ctx, g.CLIToken, t+"/hooks?per_page=100", &hooks); err != nil {
			res.Details = append(res.Details, res.ReadErrors.Line(t+": "+Trunc(err.Error(), 70)))
			res.Status = worse(res.Status, provider.Warn)
			continue
		}
		found := false
		for _, h := range hooks {
			if !g.urlMatches(h.Config.URL) {
				continue
			}
			found = true
			switch {
			case !h.Active:
				res.Details = append(res.Details, t+": hook is not active")
				res.Status = worse(res.Status, provider.Fail)
			case !slices.Contains(h.Events, "workflow_job") && !slices.Contains(h.Events, "*"):
				res.Details = append(res.Details, t+": hook has no workflow_job event")
				res.Status = worse(res.Status, provider.Fail)
			default:
				ok++
			}
		}
		if !found {
			res.Details = append(res.Details, fmt.Sprintf("%s: no hook to the controller (%d other hooks)", t, len(hooks)))
			res.Status = worse(res.Status, provider.Fail)
		}
	}
	res.Reason = fmt.Sprintf("%d of %d targets have a working hook to the controller", ok, len(targets))
	if res.Status != provider.Pass {
		res.Fix = "activate or add the hook: URL " + want + ", JSON, event Workflow jobs, the webhook secret"
	}
	return res
}

type delivery struct {
	ID          int64     `json:"id"`
	GUID        string    `json:"guid"`
	DeliveredAt time.Time `json:"delivered_at"`
	StatusCode  int       `json:"status_code"`
	Status      string    `json:"status"`
	Event       string    `json:"event"`
}

func (g *GitHubChecks) deliveries(ctx context.Context) provider.Result {
	now := g.now()
	since := now.Add(-24 * time.Hour)
	var in deliveryList
	c, cerr := g.credential(ctx)
	if cerr == nil && c.Kind == "app" {
		in.App = true
		a, err := g.app(c)
		if err != nil {
			return provider.Result{Status: provider.Fail, Reason: "App key: " + err.Error(), Fix: "store a valid PEM key"}
		}
		rd, err := a.ReadDeliveries(ctx, "", since, github.DeliveryPages)
		if err != nil {
			return provider.Result{Status: provider.Fail, Reason: "App deliveries: " + Trunc(err.Error(), 80), Fix: fixAppAPI}
		}
		for _, d := range rd.Deliveries {
			in.All = append(in.All, delivery{ID: d.ID, GUID: d.GUID, DeliveredAt: d.DeliveredAt, StatusCode: d.StatusCode, Event: d.Event})
		}
		if rd.Next != "" {
			// The read stopped at the page limit before it got to since.
			in.Cut = true
			in.Notes = append(in.Notes, fmt.Sprintf("the list stops at %d App deliveries: the check covers the last %s, not 24h",
				len(rd.Deliveries), Short(now.Sub(oldestDelivery(in.All)))))
		}
	} else {
		targets := g.hookTargets(ctx)
		if g.CLIToken == "" || len(targets) == 0 {
			return provider.Result{Status: provider.Skip, Reason: "needs --repo and a GitHub token", Fix: fixRepoToken(len(targets) == 0, g.CLIToken == "")}
		}
		for _, t := range targets {
			var hooks []hook
			if _, err := g.GH.Get(ctx, g.CLIToken, t+"/hooks?per_page=100", &hooks); err != nil {
				in.Notes = append(in.Notes, t+": "+Trunc(err.Error(), 60))
				continue
			}
			for _, h := range hooks {
				if !g.urlMatches(h.Config.URL) {
					continue
				}
				var ds []delivery
				if _, err := g.GH.Get(ctx, g.CLIToken, fmt.Sprintf("%s/hooks/%d/deliveries?per_page=%d", t, h.ID, hookDeliveryPage), &ds); err != nil {
					in.Notes = append(in.Notes, t+": deliveries: "+Trunc(err.Error(), 60))
					continue
				}
				var hookAll []delivery
				for _, d := range ds {
					if !d.DeliveredAt.Before(since) {
						hookAll = append(hookAll, d)
					}
				}
				if len(ds) >= hookDeliveryPage && len(hookAll) == len(ds) {
					// One full page, and each delivery is newer than since.
					in.Cut = true
					in.Notes = append(in.Notes, fmt.Sprintf("%s: the list stops at one page of %d deliveries: the check covers the last %s of this hook, not 24h",
						t, hookDeliveryPage, Short(now.Sub(oldestDelivery(hookAll)))))
				}
				in.All = append(in.All, hookAll...)
			}
		}
	}
	return summarizeDeliveries(in, now)
}

// hookDeliveryPage is the page size of the repository hook deliveries
// list. The check reads one page of each hook.
const hookDeliveryPage = 100

// deliveryList is the input of summarizeDeliveries.
type deliveryList struct {
	// All are the deliveries of the last 24 h, or of a shorter time when
	// Cut is true.
	All []delivery
	// Notes are the details of read errors and of a cut list.
	Notes []string
	// App tells that All are the App deliveries. Only then does the App
	// janitor redeliver a failed workflow_job webhook.
	App bool
	// Cut tells that a list stopped at its limit before 24 h.
	Cut bool
}

// oldestDelivery returns the oldest delivery time of ds.
func oldestDelivery(ds []delivery) time.Time {
	var t time.Time
	for _, d := range ds {
		if t.IsZero() || d.DeliveredAt.Before(t) {
			t = d.DeliveredAt
		}
	}
	return t
}

// summarizeDeliveries groups the deliveries by GUID, as
// github.FailedDeliveries does. A webhook (one GUID) failed when no
// delivery of it got a 2xx answer. A webhook with a failed delivery and a
// later 2xx delivery (a redelivery) is not a failure: the check counts it
// and shows an INFO detail. The reason counts the deliveries, the
// webhooks and the failed webhooks. The counts and the code of the newest
// delivery of a failed webhook go in the result, never a payload.
//
// A failed ping webhook is not a failure: it carries no job. The check
// shows an INFO detail for it (fault 3 of the M1 record in
// the end-to-end test results). When all webhooks are failed pings, the result is
// a WARN: no delivery shows that the webhooks work.
//
// The App janitor redelivers only a failed workflow_job webhook of the
// App with a retryable code (github.FailedDeliveries). A 3xx answer is a
// redirect, not a refusal: GitHub does not follow it.
func summarizeDeliveries(in deliveryList, now time.Time) provider.Result {
	all := in.All
	type webhook struct {
		ok, bad bool
		last    delivery
		n       int
	}
	by := map[string]*webhook{}
	var order []string
	var last time.Time
	for _, d := range all {
		if d.DeliveredAt.After(last) {
			last = d.DeliveredAt
		}
		k := d.GUID
		if k == "" {
			k = fmt.Sprintf("id:%d", d.ID) // no GUID: each delivery is one webhook
		}
		h, seen := by[k]
		if !seen {
			h = &webhook{}
			by[k] = h
			order = append(order, k)
		}
		h.n++
		if h.n == 1 || d.DeliveredAt.After(h.last.DeliveredAt) {
			h.last = d
		}
		if d.StatusCode >= 200 && d.StatusCode < 300 {
			h.ok = true
		} else {
			h.bad = true
		}
	}
	codes := map[string]int{}
	var failed, failedHour, refused, redirected, janitor, again, pings int
	for _, k := range order {
		h := by[k]
		if h.ok {
			if h.bad {
				again++
			}
			continue
		}
		d := h.last
		if d.Event == "ping" {
			// A ping carries no job. GitHub sends it when the owner
			// creates the App, often before the controller saved the
			// App and its secret: then the answer is 401.
			pings++
			continue
		}
		failed++
		if now.Sub(d.DeliveredAt) <= time.Hour {
			failedHour++
		}
		switch {
		case d.StatusCode >= 300 && d.StatusCode < 400:
			redirected++
		case d.StatusCode >= 400 && d.StatusCode < 500 && !github.Retryable(d.StatusCode):
			refused++
		}
		if in.App && d.Event == "workflow_job" && github.Retryable(d.StatusCode) {
			janitor++
		}
		c := fmt.Sprintf("HTTP %d", d.StatusCode)
		if d.StatusCode == 0 {
			c = "no answer"
			if d.Status != "" {
				c = Trunc(textcut.Printable(d.Status), 40)
			}
		}
		codes[c]++
	}
	r := provider.Result{Status: provider.Pass, Details: in.Notes}
	if len(all) == 0 {
		r.Status = provider.Warn
		r.Reason = "no deliveries in 24h"
		r.Fix = "run a job with a jobvm label, then run doctor again"
		if len(in.Notes) > 0 {
			r.Reason = "could not read deliveries"
		}
		return r
	}
	window := "in 24h"
	if in.Cut {
		window = "in less than 24h (the list is cut)"
	}
	r.Reason = fmt.Sprintf("%d deliveries (%d webhooks) %s, %d webhooks failed (%d in 1h), last %s ago",
		len(all), len(order), window, failed, failedHour, Short(now.Sub(last)))
	var keys []string
	for k := range codes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		r.Details = append(r.Details, fmt.Sprintf("%s: %d", k, codes[k]))
	}
	if refused > 0 {
		r.Details = append(r.Details, fmt.Sprintf("%d failed webhooks got a refusal (4xx); the janitor does not send them again", refused))
	}
	if redirected > 0 {
		r.Details = append(r.Details, fmt.Sprintf("%d failed webhooks got a redirect (3xx); GitHub does not follow it, and the janitor does not send them again", redirected))
	}
	if again > 0 {
		r.Details = append(r.Details, fmt.Sprintf("INFO: %d webhooks were delivered again", again))
	}
	if pings > 0 {
		r.Details = append(r.Details, fmt.Sprintf("INFO: %d ping webhooks failed; a ping carries no job, and the check does not count it as a failure "+
			"(GitHub sends the ping when the App is made, often before the controller saved the App and its webhook secret)", pings))
		if pings == len(order) {
			// Only failed pings: no delivery shows that the webhooks work.
			r.Status = provider.Warn
			r.Fix = "run a job with a jobvm label, then run doctor again"
		}
	}
	switch {
	case failedHour > 0:
		r.Status = provider.Fail
		r.Fix = "401: the webhook secret differs; 5xx: see controller logs; no answer: check the URL"
	case failed > 0:
		r.Status = provider.Warn
		switch {
		case janitor == failed:
			r.Fix = "see the failed deliveries in the hook settings; the App janitor redelivers them"
		case janitor > 0:
			r.Fix = fmt.Sprintf("see the failed deliveries in the hook settings; the App janitor redelivers %d of them (workflow_job only); redeliver the others there", janitor)
		default:
			r.Fix = "see the failed deliveries in the hook settings and redeliver them there; the App janitor redelivers only workflow_job webhooks of the App"
		}
	}
	switch {
	case failed > 0 && refused == failed:
		r.Fix = "4xx: the controller refused the webhook (403: policy, 400: bad JSON); see controller logs"
	case failed > 0 && redirected == failed:
		r.Fix = "3xx: the webhook URL redirects, and GitHub does not follow a redirect; set the controller URL"
	}
	return r
}

// Job is a workflow job as the GitHub API gives it.
type Job struct {
	ID           int64     `json:"id"`
	RunID        int64     `json:"run_id"`
	Name         string    `json:"name"`
	WorkflowName string    `json:"workflow_name"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	Labels       []string  `json:"labels"`
	RunnerName   string    `json:"runner_name"`
	CreatedAt    time.Time `json:"created_at"`
	StartedAt    time.Time `json:"started_at"`
	HTMLURL      string    `json:"html_url"`
}

// IsJobVM tells if a job asks for a JobVM runner (a jobvm or a RunsOn label).
func (j Job) IsJobVM() bool { return labels.IsJobVM(j.Labels) }

// RecentJobs returns up to n JobVM jobs of the repository, newest runs first.
// status filters the runs ("" for all, "queued", "in_progress").
func RecentJobs(ctx context.Context, gh *GH, token, repo, status string, n int) ([]Job, error) {
	return recentJobs(ctx, gh, token, repo, status, n, nil)
}

// recentJobs is RecentJobs with a filter: keep (nil: all) selects the
// JobVM jobs that count.
func recentJobs(ctx context.Context, gh *GH, token, repo, status string, n int, keep func(Job) bool) ([]Job, error) {
	return recentJobsSeen(ctx, gh, token, repo, status, n, keep, nil)
}

// recentJobsSeen is recentJobs that also gives each other job to skipped
// (nil: none): a job with no JobVM label, or one that keep refuses.
func recentJobsSeen(ctx context.Context, gh *GH, token, repo, status string, n int, keep func(Job) bool, skipped func(Job)) ([]Job, error) {
	rp, err := repoAPIPath(repo)
	if err != nil {
		return nil, err
	}
	q := "?per_page=30"
	if status != "" {
		q += "&status=" + url.QueryEscape(status)
	}
	var runs struct {
		Runs []struct {
			ID int64 `json:"id"`
		} `json:"workflow_runs"`
	}
	if _, err := gh.Get(ctx, token, "/repos/"+rp+"/actions/runs"+q, &runs); err != nil {
		return nil, err
	}
	var out []Job
	for _, r := range runs.Runs {
		var js struct {
			Jobs []Job `json:"jobs"`
		}
		if _, err := gh.Get(ctx, token, fmt.Sprintf("/repos/%s/actions/runs/%d/jobs?per_page=100", rp, r.ID), &js); err != nil {
			return nil, err
		}
		for _, j := range js.Jobs {
			if j.IsJobVM() && (keep == nil || keep(j)) {
				out = append(out, j)
			} else if skipped != nil {
				skipped(j)
			}
		}
		if len(out) >= n {
			break
		}
	}
	if len(out) > n {
		out = out[:n]
	}
	return out, nil
}

// installEnv is the env of the install: JOBVM_ENV, else --env (as
// NextStep does), else the default env.
func (g *GitHubChecks) installEnv() string {
	if g.Install != nil && g.Install.Env != "" {
		return g.Install.Env
	}
	if g.Env != "" {
		return g.Env
	}
	return "production"
}

// ownJob tells if the install takes the job (JobOfEnv).
func (g *GitHubChecks) ownJob(j Job) bool {
	return JobOfEnv(j, g.installEnv())
}

// JobOfEnv tells if an install with env takes the job: the env of the
// job labels (the default env without env=) is env. "" is the default
// env. Jobs of another install in the same repository do not count (the
// controller does the same test, internal/server jobEnv).
func JobOfEnv(j Job, env string) bool {
	if env == "" {
		env = "production"
	}
	return jobEnv(j) == env
}

// jobEnv is the env that the labels of a job ask for.
func jobEnv(j Job) string {
	return cmp.Or(labels.EnvOf(j.Labels), "production")
}

// Ignored tells why an install with env ignores the job, from the labels
// of the job. ok is false when the install takes the job, and for a job
// with labels for other runners only.
func Ignored(j Job, env string) (events.Why, bool) {
	if !j.IsJobVM() {
		if l := labels.NearMiss(j.Labels); l != "" {
			return events.WhyLabel(l), true
		}
		return events.Why{}, false
	}
	if JobOfEnv(j, env) {
		return events.Why{}, false
	}
	return events.WhyEnv(jobEnv(j), env), true
}

// ignoredJobs collects the waiting jobs that the install ignores.
type ignoredJobs struct {
	n     int
	lines []string
	first events.Why
}

func (l *ignoredJobs) add(repo string, j Job, env string, minAge time.Duration, now time.Time) {
	age := now.Sub(j.CreatedAt)
	if j.Status != "queued" || age < minAge {
		return
	}
	w, ok := Ignored(j, env)
	if !ok {
		return
	}
	if l.n++; l.n == 1 {
		l.first = w
	}
	if l.n <= 5 {
		l.lines = append(l.lines, fmt.Sprintf("%s job %d queued %s: %s", repo, j.ID, Short(age), w.Reason))
	}
}

// envNote names the env in a result when it is not the default env.
func (g *GitHubChecks) envNote() string {
	if e := g.installEnv(); e != "production" {
		return " with env=" + e
	}
	return ""
}

// firstLabel is a runs-on label for a first job on this install. A job
// without env=ENV goes to the install with the default env.
func (g *GitHubChecks) firstLabel() string {
	if e := g.installEnv(); e != "production" {
		return "jobvm/cpu=2/env=" + e
	}
	return "jobvm/cpu=2"
}

func (g *GitHubChecks) latency(ctx context.Context) provider.Result {
	if len(g.Repos) == 0 || g.CLIToken == "" {
		return provider.Result{Status: provider.Skip, Reason: "needs --repo and a GitHub token", Fix: fixRepoToken(len(g.Repos) == 0, g.CLIToken == "")}
	}
	n := g.Jobs
	if n <= 0 {
		n = 20
	}
	var vals []time.Duration
	var details []string
	queued := 0
	var unread unreadRepos
	var ignored ignoredJobs
	for _, repo := range g.Repos {
		jobs, err := recentJobsSeen(ctx, g.GH, g.CLIToken, repo, "", n, g.ownJob, func(j Job) {
			ignored.add(repo, j, g.installEnv(), 0, g.now())
		})
		if err != nil {
			unread.add(repo, err)
			continue
		}
		var rv []time.Duration
		for _, j := range jobs {
			if j.Status == "queued" {
				queued++
				continue
			}
			if j.StartedAt.IsZero() || j.StartedAt.Before(j.CreatedAt) {
				continue
			}
			rv = append(rv, j.StartedAt.Sub(j.CreatedAt))
		}
		if len(rv) > 0 {
			details = append(details, fmt.Sprintf("%s: n=%d p50 %s p90 %s", repo, len(rv), Short(Percentile(rv, 50)), Short(Percentile(rv, 90))))
		} else {
			details = append(details, repo+": no started jobvm jobs"+g.envNote())
		}
		vals = append(vals, rv...)
	}
	if unread.all(len(g.Repos)) {
		return unread.result()
	}
	if len(vals) == 0 {
		fix := "run a workflow job with runs-on: " + g.firstLabel() + ", then run the first-job stage again"
		if ignored.n > 0 {
			// The usual first job that waits with no reason: its label
			// selects another install or none.
			details = append(details, ignored.lines...)
			fix = ignored.first.Next + ". Then run the first-job stage again"
		}
		r := provider.Result{Status: provider.Warn, Reason: "no started jobvm jobs" + g.envNote() + " found", Details: details, Fix: fix}
		unread.addTo(&r)
		return r
	}
	p50, p90 := Percentile(vals, 50), Percentile(vals, 90)
	r := provider.Result{Status: provider.Pass, Details: details,
		Reason: fmt.Sprintf("n=%d p50 %s p90 %s max %s", len(vals), Short(p50), Short(p90), Short(Percentile(vals, 100)))}
	if queued > 0 {
		r.Details = append(r.Details, fmt.Sprintf("%d jobs still queued", queued))
	}
	if p90 > 3*time.Minute {
		r.Status = provider.Warn
		r.Fix = "check GCE create time, image boot time and NAT ports"
	}
	unread.addTo(&r)
	return r
}

// stuck finds jobvm jobs that stay queued for more than 10 minutes. The
// usual causes are a lost webhook, no capacity or quota, or a VM that ran
// another job with the same labels (seen in an end-to-end test).
func (g *GitHubChecks) stuck(ctx context.Context) provider.Result {
	if len(g.Repos) == 0 || g.CLIToken == "" {
		return provider.Result{Status: provider.Skip, Reason: "needs --repo and a GitHub token", Fix: fixRepoToken(len(g.Repos) == 0, g.CLIToken == "")}
	}
	r := provider.Result{Status: provider.Pass}
	total, old := 0, 0
	var unread unreadRepos
	var ignored ignoredJobs
	var ids []int64
	lines := map[int64]int{} // job ID: its line in r.Details
	for _, repo := range g.Repos {
		jobs, err := recentJobsSeen(ctx, g.GH, g.CLIToken, repo, "queued", 50, g.ownJob, func(j Job) {
			ignored.add(repo, j, g.installEnv(), stuckAge, g.now())
		})
		if err != nil {
			unread.add(repo, err)
			continue
		}
		for _, j := range jobs {
			if j.Status != "queued" {
				continue
			}
			total++
			age := g.now().Sub(j.CreatedAt)
			if age > stuckAge {
				old++
				ids, lines[j.ID] = append(ids, j.ID), len(r.Details)
				r.Items = append(r.Items, provider.Item{Name: fmt.Sprintf("Job %d, %s", j.ID, repo), Problem: "Waits for " + Short(age) + ".", Severity: provider.High})
				r.Details = append(r.Details, fmt.Sprintf("%s job %d queued %s: %s", repo, j.ID, Short(age), textcut.Printable(strings.Join(j.Labels, " "))))
			}
		}
	}
	if unread.all(len(g.Repos)) {
		return unread.result()
	}
	r.Reason = fmt.Sprintf("%d jobvm jobs queued, none older than 10m", total)
	if old > 0 {
		r.Status = provider.Warn
		r.Reason = fmt.Sprintf("%d of %d queued jobvm jobs wait more than 10m", old, total)
		r.Fix = docsurl.Links("read the lines of one job: jobvm logs --project PROJECT JOB_ID; check gcp.errors (quota, capacity) and gh.deliveries; see docs/troubleshooting.md")
		g.addWhys(ctx, &r, ids, lines)
	}
	if ignored.n > 0 {
		// Normal with more than one install: no WARN.
		r.Reason += fmt.Sprintf("; this install ignores %d more waiting jobs, for example: %s. %s", ignored.n, ignored.lines[0], ignored.first.Next)
		r.Details = append(r.Details, ignored.lines...)
	}
	unread.addTo(&r)
	return r
}

// stuckAge is the age of a queued job that gh.stuck reports.
const stuckAge = 10 * time.Minute

// addWhys adds the reason of each waiting job to its line, and makes the
// next step of the first one the fix.
func (g *GitHubChecks) addWhys(ctx context.Context, r *provider.Result, ids []int64, lines map[int64]int) {
	if g.JobWhys == nil {
		return
	}
	whys, err := g.JobWhys(ctx, g.now().Add(-24*time.Hour), ids)
	if err != nil {
		r.Details = append(r.Details, r.ReadErrors.Line("no reason of the jobs: "+Trunc(err.Error(), 120)))
		return
	}
	first := true
	for _, id := range ids {
		w, ok := whys[id]
		if !ok {
			continue
		}
		r.Details[lines[id]] += "; " + w.Line()
		if i := slices.Index(ids, id); i < len(r.Items) && !w.Unchecked {
			r.Items[i].Problem = strings.TrimSuffix(r.Items[i].Problem, ".") + ": " + w.Reason
		}
		// A VM of the project can write the lines of an Unchecked reason:
		// it stays a detail with its note, and it is not the fix.
		if first && !w.Unchecked {
			first = false
			r.Fix = fmt.Sprintf("job %d: %s. For another job: jobvm logs --project PROJECT JOB_ID", id, w.Next)
		}
	}
}

func rank(s provider.Status) int {
	switch s {
	case provider.Fail:
		return 3
	case provider.Warn:
		return 2
	case provider.Skip:
		return 1
	}
	return 0
}

func worse(a, b provider.Status) provider.Status {
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// Worse returns the more severe of two statuses.
func Worse(a, b provider.Status) provider.Status { return worse(a, b) }

// fixCLIToken is the fix when the CLI has no GitHub token.
const fixCLIToken = "export GITHUB_TOKEN or run gh auth login"

// fixAppAPI is the fix when a GitHub App API call fails.
const fixAppAPI = "check the App ID and the private key, then run the github stage again"

// fixRepoToken is the fix of a check that needs --repo and a GitHub token
// of the CLI. It names only what is missing.
func fixRepoToken(noRepo, noToken bool) string {
	var s []string
	if noRepo {
		s = append(s, "add --repo owner/name")
	}
	if noToken {
		s = append(s, fixCLIToken)
	}
	return strings.Join(s, "; ")
}
