// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package provider defines the ports that a JobVM provider implements.
//
// This file holds the Doctor port: the health checks that the jobvm CLI
// runs against one install. It has no cloud SDK imports.
package provider

import (
	"context"
	"fmt"
)

// Status is the result of one check.
type Status string

// The check results. Skip means that the check could not run (for example,
// a missing flag or no permission to read the data).
const (
	Pass Status = "PASS"
	Warn Status = "WARN"
	Fail Status = "FAIL"
	Skip Status = "SKIP"
)

// Result is the outcome of one check. Reason and Fix are one line each.
// A check must never put a secret value in a Result.
//
// Headline, Impact, Items and Steps are the same facts for a person with a
// phone. The JSON output has them next to reason, fix and details, which do
// not change. A check sets those that it knows; core.Complete
// (internal/doctor/headline.go) fills in the others.
type Result struct {
	Status  Status   `json:"status"`
	Reason  string   `json:"reason"`
	Fix     string   `json:"fix,omitempty"`
	Details []string `json:"details,omitempty"`
	// Headline is the conclusion in plain words, one line of at most
	// MaxHeadline characters. The text output of the doctor and the console
	// show it in place of Reason.
	Headline string `json:"headline,omitempty"`
	// Impact tells in one line what a WARN or a FAIL means for the jobs.
	Impact string `json:"impact,omitempty"`
	// Items has one row for each thing that is wrong, the worst first.
	Items []Item `json:"items,omitempty"`
	// Steps tell what to do, one action in each step. Empty: Fix tells it.
	Steps []string `json:"steps,omitempty"`
	// ReadErrors are the lines of Details that tell about a failed read.
	// The text output always shows them. Not in the JSON output.
	ReadErrors ReadErrors `json:"-"`
}

// MaxHeadline is the largest count of characters of a Headline. A phone
// shows about 45 characters in one line.
const MaxHeadline = 90

// Severity tells how much an Item hurts the jobs.
type Severity string

// The severities of an Item, the worst first.
const (
	High   Severity = "high"   // jobs wait or fail
	Medium Severity = "medium" // jobs can wait or fail soon
	Low    Severity = "low"    // the jobs go on
)

// Item is one thing that is wrong. Each text is one short line.
type Item struct {
	Name     string   `json:"name"`              // plain words: "IP addresses"
	Where    string   `json:"where,omitempty"`   // the region, when the check has one: "us-central1"
	ID       string   `json:"id,omitempty"`      // the name in the cloud: "IN_USE_ADDRESSES us-central1"
	Problem  string   `json:"problem,omitempty"` // what is wrong
	Severity Severity `json:"severity,omitempty"`
	Now      string   `json:"now,omitempty"`  // the value now: "50"
	Want     string   `json:"want,omitempty"` // the value that solves it: "75"
	// UsedPct is the peak use of Now in percent. It can be more than 100.
	// 0: no value.
	UsedPct int    `json:"used_pct,omitempty"`
	Command string `json:"command,omitempty"` // the command that solves only this item
	Note    string `json:"note,omitempty"`    // why there is no command
}

// ReadErrors marks detail lines as read errors:
//
//	r.Details = append(r.Details, r.ReadErrors.Line("list tasks: "+err.Error()))
type ReadErrors []string

// Line marks the line and returns it.
func (e *ReadErrors) Line(s string) string {
	*e = append(*e, s)
	return s
}

// Check is one named health check.
type Check struct {
	ID    string
	Title string
	Run   func(ctx context.Context) Result
}

// Credential is the GitHub credential that the controller uses.
// The CLI uses it in memory only and never prints it.
type Credential struct {
	Kind       string // "token", "app" or "none"
	Source     string // where it came from, for example "secret jobvm-github-token"
	Token      string // Kind "token"
	AppID      int64  // Kind "app"
	PrivateKey []byte // Kind "app", PEM
	// AppPending is true for Kind "none" when the install uses a GitHub
	// App, but the App setup is not done. Such an install uses the App
	// webhook, not a repository hook.
	AppPending bool
}

// Install is what a provider found out about one install. The core uses it
// for the provider-neutral checks (GitHub auth, webhooks, start latency).
type Install struct {
	Provider      string
	Name          string
	ControllerURL string   // the webhook URL is ControllerURL + "/webhook"
	ServiceURLs   []string // all URLs that reach the controller
	RunnerScope   string   // "repo", "org" or "auto" (internal/runnerscope)
	Owners        []string // JOBVM_ALLOWED_OWNERS
	GitHubHost    string   // JOBVM_GITHUB_HOST; "" is github.com (docs/ghes.md)
	RunnerVersion string   // JOBVM_RUNNER_VERSION; "" when not known
	Env           string   // JOBVM_ENV; "" when not known or the default env
	// GitHubCredential loads the controller's GitHub credential. Nil means unknown.
	GitHubCredential func(ctx context.Context) (Credential, error)
	// GitLab is the GitLab intake of the install (preview, docs/gitlab.md).
	// Nil: GitLab is off.
	GitLab *GitLabInstall
	// Labels are the label settings of the controller. Nil: not known.
	Labels *LabelSettings
}

// LabelSettings are the settings that tell which labels are JobVM labels.
type LabelSettings struct {
	RunsOn string // JOBVM_RUNSON_LABELS, a bool
	Plain  string // JOBVM_PLAIN_LABELS, a JSON object
}

// GitLabInstall is the GitLab setting of an install (JOBVM_GITLAB).
type GitLabInstall struct {
	URL      string
	Projects []string
	Groups   []string
	// WebhookSecret tells that the controller has a signing token
	// (JOBVM_GITLAB_WEBHOOK_SECRET). The CLI never reads its value.
	WebhookSecret bool
	// Token loads the GitLab API token of the controller. The CLI uses it
	// in memory only and never prints it. Nil: no secret access.
	Token func(ctx context.Context) (string, error)
	// Unprotected is gitlab.unprotected_runners: the runners take jobs of
	// unprotected branches and merge requests too.
	Unprotected bool
	// Launch is gitlab.launch: the controller starts VMs for GitLab jobs.
	Launch bool
	// RotateDays is gitlab.rotate_days: the token age in days of a
	// rotation. 0: no rotation on a schedule.
	RotateDays int
	// SpotRetry is gitlab.spot_retry: the janitor retries a job whose spot
	// VM was preempted, with the API token.
	SpotRetry bool
	// Install is the install name of the runner names (jobvm-INSTALL-).
	Install string
	// InstallID is the install-unique part of the runner names
	// (gitlab.Config.InstallID). Empty: the earlier names.
	InstallID string
	// TokenSecretPrefix is the start of the token secret IDs. Empty: the
	// controller keeps the runner tokens in memory only.
	TokenSecretPrefix string
	// Env is the install env (JOBVM_ENV) of the tags.
	Env string
	// TokenSecretHasValue tells if a token secret exists and has an
	// enabled version. A secret with no version (its version write
	// failed) gives false. It reads the version list, never a value.
	// Nil: no access.
	TokenSecretHasValue func(ctx context.Context, id string) (bool, error)
	// Setup asks the controller to apply a runner setup (the JSON body of
	// POST /tasks/gitlab-setup). GCP: one Cloud Task in the queue of the
	// install. Nil: not possible.
	Setup func(ctx context.Context, body []byte) error
}

// DoctorOptions are the CLI flags that select and tune the checks.
type DoctorOptions struct {
	Name         string            // install name prefix, for example "jobvm"
	Project      string            // cloud project or account
	Region       string            // cloud region
	TerraformDir string            // optional folder with terraform.tfstate
	Repos        []string          // owner/name repositories to inspect
	Params       map[string]string // provider-specific options
}

// Doctor is the port that a provider implements for the CLI.
type Doctor interface {
	// Discover finds the install and returns its facts and the provider checks.
	Discover(ctx context.Context, o DoctorOptions) (*Install, []Check, error)
}

// Preflighter is the optional port for the preflight stage. A Doctor
// implements it when it can check a project or a host before the
// install. Preflight must not need an installed controller.
type Preflighter interface {
	Preflight(ctx context.Context, o DoctorOptions) ([]Check, error)
}

// RegisterDoctor adds a Doctor factory. Providers call it in init().
// It is Register(KindDoctor, name, f).
func RegisterDoctor(name string, f func() Doctor) {
	Register(KindDoctor, name, f)
}

// NewDoctor returns the Doctor of a provider.
func NewDoctor(name string) (Doctor, error) {
	f, err := Lookup(KindDoctor, name)
	if err != nil {
		return nil, fmt.Errorf("provider: no doctor for %q (have %v)", name, DoctorNames())
	}
	return f.(func() Doctor)(), nil
}

// DoctorNames returns the registered provider names.
func DoctorNames() []string { return Names(KindDoctor) }
