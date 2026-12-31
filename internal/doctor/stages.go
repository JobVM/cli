// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/firstjob"
	"github.com/jobvm/cli/provider"
)

// Stage is one step of the install. Each stage has its own checks.
type Stage string

// The stages, in install order.
const (
	// Preflight runs before terraform apply (or before the home-lab start).
	Preflight Stage = "preflight"
	// Deployed checks the installed cloud or host resources.
	Deployed Stage = "deployed"
	// GitHub checks the credential, the App or the webhook, and deliveries.
	GitHub Stage = "github"
	// FirstJob checks that jobs start, and how fast.
	FirstJob Stage = "first-job"
)

// Stages is the install order.
var Stages = []Stage{Preflight, Deployed, GitHub, FirstJob}

// DefaultStages is what "jobvm doctor" without --stage runs. It is the
// check set of the first CLI version: all stages after the install.
var DefaultStages = []Stage{Deployed, GitHub, FirstJob}

// ParseStages reads a comma-separated stage list. "all" is all stages.
// An empty string gives DefaultStages.
func ParseStages(s string) ([]Stage, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return DefaultStages, nil
	}
	if s == "all" {
		return Stages, nil
	}
	var out []Stage
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		found := false
		for _, st := range Stages {
			if string(st) == p {
				out = append(out, st)
				found = true
			}
		}
		if !found {
			return nil, fmt.Errorf("unknown stage %q (want preflight, deployed, github, first-job or all)", p)
		}
	}
	return out, nil
}

// githubStage holds the check IDs of the github stage (the forge stage:
// GitHub, and GitLab in preview). Other gh.* checks belong to first-job.
var githubStage = map[string]bool{
	"gh.cli-token": true, "gh.host": true, "gh.auth": true, "gh.checks-permission": true, "gh.workflow-run-event": true, "gh.runner-scope": true, "gh.repo-access": true, "gh.webhook": true, "gh.deliveries": true,
	// The GitLab checks (gitlab.go, preview): the forge credential and the
	// webhook, as gh.auth and gh.webhook; the runner rules and tokens.
	"gitlab.api": true, "gitlab.webhook": true, "gitlab.protected": true, "gitlab.tokens": true,
	"gitlab.rotation": true, "gitlab.retry-user": true,
}

// firstJobStage holds the provider check IDs of the first-job stage: they
// look at the VMs of the jobs, not at the installed resources.
var firstJobStage = map[string]bool{
	"gcp.boot-failures": true,
}

// StageOf returns the stage of a check ID. Preflight check IDs start with
// "pre.". Provider checks without that prefix belong to deployed, except
// the checks of firstJobStage.
func StageOf(id string) Stage {
	switch {
	case strings.HasPrefix(id, "pre."):
		return Preflight
	case githubStage[id]:
		return GitHub
	case firstJobStage[id]:
		return FirstJob
	case strings.HasPrefix(id, "gh."):
		return FirstJob
	}
	return Deployed
}

// SelectStages keeps the checks of the given stages, in their order.
func SelectStages(checks []provider.Check, stages []Stage) []provider.Check {
	want := map[Stage]bool{}
	for _, s := range stages {
		want[s] = true
	}
	var out []provider.Check
	for _, c := range checks {
		if want[StageOf(c.ID)] {
			out = append(out, c)
		}
	}
	return out
}

// Has tells if the list holds the stage.
func Has(stages []Stage, s Stage) bool {
	for _, x := range stages {
		if x == s {
			return true
		}
	}
	return false
}

// Preflighter is the optional preflight port of a Doctor. It lives in
// the public package provider; this alias keeps the old name.
type Preflighter = provider.Preflighter

// StepContext is what NextStep needs to write exact commands.
type StepContext struct {
	Provider string
	Flags    string   // the install flags, for example "--project p --region r"
	Repos    []string // owner/name
	Dir      string   // the folder that jobvm init wrote, if known
	IaC      string   // "terraform" or "tofu"; empty is "terraform"
	Env      string   // the env of the install; empty or "production" is the default env
	Web      string   // the address of GitHub; empty is https://github.com
}

// reSecretVersions reads a detail line of the check gcp.secrets.
var reSecretVersions = regexp.MustCompile(`^(JOBVM_GITHUB_APP|GITHUB_APP_PRIVATE_KEY|GITHUB_TOKEN): [^,]+, (\d+) versions`)

// secretsRead tells if the run read the secrets of the install. With --only,
// or with no right to read them, it is not known if a credential is there.
func secretsRead(rs []Report) bool {
	for _, r := range rs {
		if r.ID == "gcp.secrets" {
			return r.Status == provider.Pass || hasCredential(rs)
		}
	}
	return false
}

// hasCredential tells if the controller has a GitHub credential. Terraform
// makes the first version of the App secret with no App in it; the setup page
// adds the second one.
func hasCredential(rs []Report) bool {
	for _, r := range rs {
		if r.ID != "gcp.secrets" {
			continue
		}
		for _, d := range r.Details {
			if m := reSecretVersions.FindStringSubmatch(d); m != nil && (m[1] != "JOBVM_GITHUB_APP" || m[2] != "1") {
				return true
			}
		}
	}
	return false
}

// NextStep returns the next action after the last stage of a run.
func NextStep(stages []Stage, rs []Report, sc StepContext) string {
	if len(stages) == 0 {
		return ""
	}
	last := stages[len(stages)-1]
	c := Counts(rs)
	doctor := "jobvm doctor --provider " + sc.Provider
	if sc.Flags != "" {
		doctor += " " + sc.Flags
	}
	if c[provider.Fail] > 0 {
		var ids []string
		for _, r := range rs {
			if r.Status == provider.Fail {
				ids = append(ids, r.ID)
			}
		}
		names := make([]string, len(stages))
		for i, st := range stages {
			names[i] = string(st)
		}
		again := doctor + " --stage " + strings.Join(names, ",")
		if len(sc.Repos) > 0 && (Has(stages, GitHub) || Has(stages, FirstJob)) {
			// The github and first-job stages read the repositories.
			again += " --repo " + strings.Join(sc.Repos, ",")
		}
		return fmt.Sprintf("fix the FAIL checks (%s), then run again: %s",
			strings.Join(ids, ", "), again)
	}
	repo := "OWNER/REPO"
	if len(sc.Repos) > 0 {
		repo = sc.Repos[0]
	}
	dir := sc.Dir
	if dir == "" {
		dir = "the folder from jobvm init"
	}
	tf := sc.IaC
	if tf == "" {
		tf = "terraform"
	}
	switch last {
	case Preflight:
		if sc.Provider == "homelab" {
			return "start the controller (INCUS_ADMIN_GID=$(getent group incus-admin | cut -d: -f3) docker compose up -d, or systemctl start jobvm-controller), then: " + doctor + " --stage deployed"
		}
		return "with jobvm install: run the same jobvm install command again (it does the next steps). With jobvm init: in " + dir + ": " + tf + " init && " + tf + " plan -out tfplan, read the plan, " + tf + " apply tfplan; then: " + doctor + " --stage deployed"
	case Deployed:
		if sc.Provider == "homelab" {
			return docsurl.Links("create and install the GitHub App (docs/homelab.md step 4), then: ") + doctor + " --stage github --repo " + repo
		}
		// The command has -chdir: doctor runs in any folder, and a plain
		// "terraform output" there reads no state.
		if sc.Provider == "gcp" && !secretsRead(rs) {
			return bundleHint(rs) + "this run did not read the GitHub credential of the install; check the GitHub side: " + doctor + " --stage github --repo " + repo
		}
		if hasCredential(rs) {
			return bundleHint(rs) + "check the GitHub side: " + doctor + " --stage github --repo " + repo
		}
		setup := "`" + tf + " -chdir=DIR output -raw setup_url` (DIR: the folder from jobvm init)"
		if sc.Dir != "" {
			setup = "`" + tf + " -chdir=" + ShellQuote(sc.Dir) + " output -raw setup_url`"
		}
		return bundleHint(rs) + "App mode: open the page from " + setup + " (valid for 24 h after the apply; the page selects the owner from allowed_owners) and install the App; token mode: add the repository webhook. Then: " + doctor + " --stage github --repo " + repo
	case GitHub:
		web := sc.Web
		if web == "" {
			web = "https://github.com"
		}
		open := ""
		if owner, name, ok := strings.Cut(repo, "/"); ok && len(sc.Repos) > 0 {
			open = " (this link makes a test workflow; read it, and commit it on GitHub: " + firstjob.URL(web, owner, name, sc.Env) + " )"
		}
		return "use `runs-on: " + firstjob.Label(sc.Env) + "` in a workflow of " + repo + open + " and run it; then: " + doctor + " --stage first-job --repo " + repo
	}
	if last == FirstJob && !Has(stages, GitHub) {
		// The first-job checks read the jobs of the repository only. With
		// no GitHub credential they can PASS, so name what this run did
		// not check (finding 9 of the fresh install test of 2026-12-05).
		ids := make([]string, len(rs))
		for i, r := range rs {
			ids[i] = r.ID + " " + string(r.Status)
		}
		return "this run checked the jobs only (" + strings.Join(ids, ", ") + "). It did not check the GitHub access (the credential, the App or the webhook). Run both stages: " +
			doctor + " --stage github,first-job --repo " + strings.Join(reposOr(sc.Repos, repo), ",")
	}
	if c[provider.Warn] > 0 {
		return "the install works; read the WARN lines, then tune the knobs and run: " + doctor
	}
	return "the install works. Tune the knobs (main.tf or jobvm.env), apply, and run: " + doctor
}

// ShellQuote returns s quoted for a shell command line when it has a
// character other than letters, digits and -_./:=@+%, (for example a
// space in a folder path, or "~", which a shell expands). It uses single quotes: they work in sh, bash,
// zsh and PowerShell. A single quote in s gets the sh escape: end the
// quote, a backslash and the quote, then a new quote.
func ShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:=@+%,", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// reposOr returns repos, or def when repos is empty.
func reposOr(repos []string, def string) []string {
	if len(repos) > 0 {
		return repos
	}
	return []string{def}
}

// bundleHint returns the cache bundle step for the deployed next_step
// when gcp.cache is WARN with a missing bundle (setup review C6). The
// WARN keeps "ok" true, so an agent that reads next_step only would
// skip the bundle, and the jobs would run with no cache. The hint
// names the step and the fix of the check. The fix of gcp.cache says
// if the controller copies the bundle from the release (bundleFix) or
// if the user must upload it, so the hint says "check", not "upload".
// It is "" in all other cases.
func bundleHint(rs []Report) string {
	for _, r := range rs {
		if r.ID != "gcp.cache" || r.Status != provider.Warn {
			continue
		}
		missing := strings.Contains(r.Reason, "bundle")
		for _, d := range r.Details {
			missing = missing || strings.Contains(d, "bundle") && strings.Contains(d, "missing")
		}
		if !missing {
			return ""
		}
		s := docsurl.Links("first check the cache bundle (gcp.cache is WARN: the cache bundle is missing; docs/ai/gcp.md step 5")
		if r.Fix != "" {
			s += "; fix: " + r.Fix
		}
		return s + "). Then "
	}
	return ""
}

// Doc is the JSON output of "jobvm doctor --json".
type Doc struct {
	Provider string         `json:"provider"`
	Name     string         `json:"name"`
	URL      string         `json:"controller_url,omitempty"`
	Stages   []Stage        `json:"stages"`
	Summary  map[string]int `json:"summary"`
	OK       bool           `json:"ok"` // no FAIL
	Next     string         `json:"next_step"`
	Checks   []Report       `json:"checks"`
}

// NewDoc builds the JSON document of a run.
func NewDoc(install *provider.Install, stages []Stage, rs []Report, next string) Doc {
	c := Counts(rs)
	d := Doc{Stages: stages, Checks: rs, Next: next, OK: c[provider.Fail] == 0,
		Summary: map[string]int{"pass": c[provider.Pass], "warn": c[provider.Warn], "fail": c[provider.Fail], "skip": c[provider.Skip]}}
	if d.Checks == nil {
		d.Checks = []Report{}
	}
	if install != nil {
		d.Provider, d.Name, d.URL = install.Provider, install.Name, install.ControllerURL
	}
	return d
}

// WriteDoc prints the document as indented JSON.
func WriteDoc(w io.Writer, d Doc) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(d)
}

func pass(format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Pass, Reason: fmt.Sprintf(format, a...)}
}

func fail(fix, format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Fail, Reason: fmt.Sprintf(format, a...), Fix: fix}
}

func skip(format string, a ...any) provider.Result {
	return provider.Result{Status: provider.Skip, Reason: fmt.Sprintf(format, a...)}
}
