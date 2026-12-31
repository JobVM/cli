// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package github has the small part of the GitHub REST API that JobVM uses.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/provider"
)

// Client calls the GitHub REST API.
type Client struct {
	BaseURL string // https://api.github.com when empty
	HTTP    *http.Client
	Tokens  TokenSource
	Now     func() time.Time // time.Now when nil (tests)
	// Reserve keeps a part of the rate limit for critical calls
	// (reserve.go). Nil: no reserve.
	Reserve *Reserve

	onResponse func(http.Header) // used by doPage
	bodyLimit  int64             // the largest answer body; 0: 4 MiB (compare.go sets more)
	observe    observeFunc       // set on the internal clients of an App in a pool
	jwtApp     int64             // the App ID on the client of the App JWT (JWTAppOf)
}

// Target is the place where a runner registers: one repository or one organization.
type Target struct {
	Owner          string
	Repo           string // empty for an organization runner
	InstallationID int64
	RunnerGroupID  int64 // 1 (Default) when 0
	// WorkFolder is the runner work folder of GenerateJITConfig. It is the
	// const WorkFolder when empty. A worker pool host uses "_work": the
	// folder of the runner copy of the job, not a path of a runner user.
	WorkFolder string
}

func (t Target) base() string {
	if t.Repo == "" {
		return "/orgs/" + url.PathEscape(t.Owner) + "/actions/runners"
	}
	return "/repos/" + url.PathEscape(t.Owner) + "/" + url.PathEscape(t.Repo) + "/actions/runners"
}

// APIError is a non-2xx answer from GitHub.
type APIError struct {
	Status  int
	Message string
	// RateLimited is true for a primary or a secondary rate limit answer
	// (403 or 429). RetryAt is the earliest time to try again.
	RateLimited bool
	RetryAt     time.Time
	// Reserved is true when the call did not go out: the reserve held a
	// low-priority call back (reserve.go). RateLimited is also true.
	Reserved bool
}

func (e *APIError) Error() string { return fmt.Sprintf("github: HTTP %d: %s", e.Status, e.Message) }

// IsStatus tells if err is an APIError with the given HTTP status.
func IsStatus(err error, status int) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == status
}

// JITConfig is the answer of generate-jitconfig.
type JITConfig struct {
	Runner           Runner `json:"runner"`
	EncodedJITConfig string `json:"encoded_jit_config"`
}

// Runner is a self-hosted runner registration.
type Runner struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // "online" or "offline"
	Busy   bool   `json:"busy"`
	// Labels are the labels of the registration. The janitor uses them to
	// find the serverless runners of the install (server/slrunners.go).
	Labels []RunnerLabel `json:"labels,omitempty"`
}

// RunnerLabel is one label of a runner registration.
type RunnerLabel struct {
	Name string `json:"name"`
}

// LabelNames returns the label names of the registration.
func (r Runner) LabelNames() []string {
	out := make([]string, 0, len(r.Labels))
	for _, l := range r.Labels {
		out = append(out, l.Name)
	}
	return out
}

// WorkFolder is the runner work folder: the same path as on GitHub-hosted
// Linux runners and on RunsOn. The job workspace is
// /home/runner/work/REPO/REPO. The runner takes an absolute path as is.
const WorkFolder = "/home/runner/work"

// GenerateJITConfig registers a one-job runner and returns its config.
func (c *Client) GenerateJITConfig(ctx context.Context, t Target, name string, runnerLabels []string) (*JITConfig, error) {
	group := t.RunnerGroupID
	if group == 0 {
		group = 1
	}
	wf := t.WorkFolder
	if wf == "" {
		wf = WorkFolder
	}
	body := map[string]any{
		"name":            name,
		"runner_group_id": group,
		"labels":          runnerLabels,
		"work_folder":     wf,
	}
	var out JITConfig
	if err := c.do(ctx, t.InstallationID, http.MethodPost, t.base()+"/generate-jitconfig", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RerunJob starts a new attempt of a workflow job (needs "actions: write").
func (c *Client) RerunJob(ctx context.Context, t Target, jobID int64) error {
	path := fmt.Sprintf("/repos/%s/%s/actions/jobs/%d/rerun", url.PathEscape(t.Owner), url.PathEscape(t.Repo), jobID)
	return c.do(ctx, t.InstallationID, http.MethodPost, path, map[string]any{}, nil)
}

// DispatchWorkflow sends a workflow_dispatch event for the workflow file
// (for example "jobvm-canary.yml") on ref, with the inputs (needs
// "actions: write"). GitHub answers 204 and starts the run later.
func (c *Client) DispatchWorkflow(ctx context.Context, t Target, workflow, ref string, inputs map[string]string) error {
	path := fmt.Sprintf("/repos/%s/%s/actions/workflows/%s/dispatches", url.PathEscape(t.Owner), url.PathEscape(t.Repo), url.PathEscape(workflow))
	in := map[string]any{"ref": ref}
	if len(inputs) > 0 {
		in["inputs"] = inputs
	}
	return c.do(ctx, t.InstallationID, http.MethodPost, path, in, nil)
}

// FindRunner returns the runner with this exact name, or nil.
func (c *Client) FindRunner(ctx context.Context, t Target, name string) (*Runner, error) {
	var out struct {
		Runners []Runner `json:"runners"`
	}
	path := t.base() + "?per_page=100&name=" + url.QueryEscape(name)
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	for _, r := range out.Runners {
		if r.Name == name {
			return &r, nil
		}
	}
	return nil, nil
}

// MaxRunnerPages limits the pages of ListRunners (100 runners each).
const MaxRunnerPages = 100

// ListRunners returns all runner registrations of the target (a
// repository, or an organization when t.Repo is empty), 100 on one page.
// It stops after MaxRunnerPages pages. When the target has more runners,
// it returns the known part and an error that wraps pages.ErrIncomplete.
// One call for each page: the
// janitor uses it in place of one FindRunner call for each VM
// (server/runnerlookup.go).
func (c *Client) ListRunners(ctx context.Context, t Target) ([]Runner, error) {
	var all []Runner
	for page := 1; page <= MaxRunnerPages; page++ {
		var out struct {
			TotalCount int      `json:"total_count"`
			Runners    []Runner `json:"runners"`
		}
		path := fmt.Sprintf("%s?per_page=100&page=%d", t.base(), page)
		if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Runners...)
		if len(out.Runners) < 100 || len(all) >= out.TotalCount {
			return all, nil
		}
	}
	return all, fmt.Errorf("%w: more than %d runners of %s/%s", pages.ErrIncomplete, len(all), t.Owner, t.Repo)
}

// DeleteRunner removes a runner registration. A missing runner is not an error.
func (c *Client) DeleteRunner(ctx context.Context, t Target, id int64) error {
	_, err := c.DeleteRunnerChecked(ctx, t, id)
	return err
}

// DeleteRunnerChecked removes a runner registration and reports whether
// GitHub deleted it (true) or answered HTTP 404 (false, nil).
func (c *Client) DeleteRunnerChecked(ctx context.Context, t Target, id int64) (deleted bool, err error) {
	err = c.do(ctx, t.InstallationID, http.MethodDelete, fmt.Sprintf("%s/%d", t.base(), id), nil, nil)
	if IsStatus(err, http.StatusNotFound) {
		return false, nil
	}
	return err == nil, err
}

// doPage does a GET and returns the cursor of the next page from the Link header.
// It sets the hook on a copy of c, so concurrent calls on one Client are safe.
func (c *Client) doPage(ctx context.Context, path string, out any) (string, error) {
	var next string
	cc := *c
	cc.onResponse = func(h http.Header) {
		for _, part := range strings.Split(h.Get("Link"), ",") {
			if strings.Contains(part, `rel="next"`) {
				if i, j := strings.Index(part, "cursor="), strings.Index(part, ">"); i >= 0 && j > i {
					next = strings.SplitN(part[i+7:j], "&", 2)[0]
				}
			}
		}
	}
	err := cc.do(ctx, 0, http.MethodGet, path, nil, out)
	return next, err
}

func (c *Client) do(ctx context.Context, inst int64, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = b
	}
	if err := c.Reserve.hold(ctx, method, path); err != nil {
		return err
	}
	if p := poolOf(c.Tokens); p != nil {
		return p.do(ctx, c, inst, method, path, body, out)
	}
	tok, err := c.Tokens.Token(ctx, inst)
	if err != nil {
		return err
	}
	return c.send(ctx, tok, inst, method, path, body, out, c.observe)
}

// observeFunc gets the result of each HTTP call: the status (0 for a
// transport error), the response headers, and the error.
type observeFunc func(inst int64, method, path string, status int, h http.Header, err error)

// send does one HTTP call with a token. The pool uses it for each try.
func (c *Client) send(ctx context.Context, tok string, inst int64, method, path string, in []byte, out any, obs observeFunc) error {
	base := c.BaseURL
	if base == "" {
		base = "https://api.github.com"
	}
	var body io.Reader
	if in != nil {
		body = bytes.NewReader(in)
	}
	if c.jwtApp != 0 {
		ctx = withJWTApp(ctx, c.jwtApp)
	}
	u := strings.TrimRight(base, "/") + path
	if strings.HasPrefix(path, "https://") || strings.HasPrefix(path, "http://") {
		u = path // GraphQL on GitHub Enterprise Server (contents.go)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "jobvm-controller")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		err = fmt.Errorf("github: %s %s: %w", method, path, err)
		if obs != nil {
			obs(inst, method, path, 0, nil, err)
		}
		return err
	}
	defer resp.Body.Close()
	cred, _ := TokenOf(ctx)
	c.Reserve.observe(cred, ownerOf(path), inst, method, path, resp.Header)
	if c.onResponse != nil {
		c.onResponse(resp.Header)
	}
	limit := c.bodyLimit
	if limit <= 0 {
		limit = 4 << 20
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, limit))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &e)
		if e.Message == "" {
			e.Message = strings.TrimSpace(string(data))
		}
		ae := &APIError{Status: resp.StatusCode, Message: method + " " + path + ": " + clipMessage(e.Message)}
		// The rate-limit check reads the full message, not the clipped one.
		ae.RateLimited, ae.RetryAt = rateLimited(resp.StatusCode, resp.Header, e.Message, c.now())
		if obs != nil {
			obs(inst, method, path, resp.StatusCode, resp.Header, ae)
		}
		return ae
	}
	if obs != nil {
		obs(inst, method, path, resp.StatusCode, resp.Header, nil)
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

// maxErrorMessage is the maximum length in bytes of the answer text in an
// APIError. A proxy can send an HTML page of some MiB, and the pool keeps
// the errors of the last calls (Pool.Status).
const maxErrorMessage = 1024

// clipMessage cuts s to maxErrorMessage bytes, on a valid UTF-8 boundary.
func clipMessage(s string) string {
	if len(s) <= maxErrorMessage {
		return s
	}
	return strings.ToValidUTF8(s[:maxErrorMessage], "") + " ... (cut)"
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// JobStatus returns the status of a workflow job: queued, in_progress, completed, ...
// The repository is needed also for organization runners.
func (c *Client) JobStatus(ctx context.Context, t Target, jobID int64) (string, error) {
	var out struct {
		Status string `json:"status"`
	}
	path := fmt.Sprintf("/repos/%s/%s/actions/jobs/%d", url.PathEscape(t.Owner), url.PathEscape(t.Repo), jobID)
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return "", err
	}
	return out.Status, nil
}

// JobInfo is the part of a workflow job that the controller needs.
type JobInfo struct {
	Status string   `json:"status"`
	Labels []string `json:"labels"`
	RunID  int64    `json:"run_id"`
	Name   string   `json:"workflow_name"`
	// JobName is the name of the job, as in the workflow_job webhook
	// (the matrix max-parallel cap of a swap launch, server/swap.go).
	JobName string `json:"name"`
	// HeadBranch is the branch of the run.
	HeadBranch string `json:"head_branch"`
	// RunnerName is the runner of a started job. It is empty for a
	// queued job.
	RunnerName string `json:"runner_name"`
	// HeadSHA is the commit of the run (the check run of a provisioning
	// failure, server/provisionfail.go).
	HeadSHA string `json:"head_sha"`
	// CreatedAt is created_at of the job (the time bound of a serverless
	// look-up of a swap launch, server/swap.go). Zero: not known.
	CreatedAt time.Time `json:"created_at"`
	// Steps are the steps of the job (the optimizer step rules,
	// internal/optimize).
	Steps []JobStep `json:"steps"`
	// The end of the job (the repair of a lost completed webhook,
	// server/lostcompleted.go).
	Conclusion  string    `json:"conclusion"`
	RunAttempt  int       `json:"run_attempt"`
	RunnerID    int64     `json:"runner_id"`
	HTMLURL     string    `json:"html_url"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

// JobStep is one step of a workflow job.
type JobStep struct {
	Name        string     `json:"name"`
	Number      int        `json:"number"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   *time.Time `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
}

// Job returns the status and the labels of a workflow job.
func (c *Client) Job(ctx context.Context, t Target, jobID int64) (*JobInfo, error) {
	var out JobInfo
	path := fmt.Sprintf("/repos/%s/%s/actions/jobs/%d", url.PathEscape(t.Owner), url.PathEscape(t.Repo), jobID)
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RunInfo, RunPull and RunRepo are the neutral types of the forge port
// (provider.RepoReader). The JSON tags are the GitHub names.
type (
	RunInfo = provider.RunInfo
	RunPull = provider.RunPull
	RunRepo = provider.RunRepo
)

// WorkflowRun returns the event and the repositories of a workflow run.
func (c *Client) WorkflowRun(ctx context.Context, t Target, runID int64) (*RunInfo, error) {
	var out RunInfo
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d", url.PathEscape(t.Owner), url.PathEscape(t.Repo), runID)
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WorkflowInfo is the neutral type provider.WorkflowInfo.
type WorkflowInfo = provider.WorkflowInfo

// Workflow returns the workflow with the ID id (the migration of the
// egress baseline key, server/egressalert.go).
func (c *Client) Workflow(ctx context.Context, t Target, id int64) (*WorkflowInfo, error) {
	var out WorkflowInfo
	path := fmt.Sprintf("/repos/%s/%s/actions/workflows/%d", url.PathEscape(t.Owner), url.PathEscape(t.Repo), id)
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PullInfo is the part of a pull request that the fork lookup of the
// cache write ref (server/cacheref.go) and the optimizer PR check
// (internal/optimize) need.
type PullInfo struct {
	Number  int    `json:"number"`
	State   string `json:"state"`
	HTMLURL string `json:"html_url,omitempty"`
	Draft   bool   `json:"draft,omitempty"`
	Head    struct {
		Ref  string   `json:"ref"`
		SHA  string   `json:"sha"`
		Repo *RunRepo `json:"repo"` // null when the fork is deleted
	} `json:"head"`
	Base struct {
		Repo *RunRepo `json:"repo"`
	} `json:"base"`
}

// OpenPullsByHead lists the open pull requests of the repository t whose
// head is the branch ref of the account owner (GET
// /repos/OWNER/REPO/pulls?head=OWNER:REF). For a private repository the
// App needs "Pull requests: read".
func (c *Client) OpenPullsByHead(ctx context.Context, t Target, owner, ref string) ([]PullInfo, error) {
	q := url.Values{"state": {"open"}, "head": {owner + ":" + ref}, "per_page": {"30"}}
	path := fmt.Sprintf("/repos/%s/%s/pulls?%s", url.PathEscape(t.Owner), url.PathEscape(t.Repo), q.Encode())
	var out []PullInfo
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// RepoInfo is the part of a repository that the git mirror check needs
// (docs/git-cache.md).
type RepoInfo struct {
	DefaultBranch string `json:"default_branch"`
	Private       bool   `json:"private"`
}

// Repository returns the default branch and the visibility of a repository.
func (c *Client) Repository(ctx context.Context, t Target) (*RepoInfo, error) {
	var out RepoInfo
	path := fmt.Sprintf("/repos/%s/%s", url.PathEscape(t.Owner), url.PathEscape(t.Repo))
	if err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AccountType returns the type of a GitHub account: "Organization" or
// "User" (GET /users/OWNER). runner_scope "auto" uses it when the
// webhook did not give the type (internal/runnerscope).
func (c *Client) AccountType(ctx context.Context, owner string, inst int64) (string, error) {
	var out struct {
		Type string `json:"type"`
	}
	if err := c.do(ctx, inst, http.MethodGet, "/users/"+url.PathEscape(owner), nil, &out); err != nil {
		return "", err
	}
	return out.Type, nil
}

func escapeSegments(s string) string {
	segs := strings.Split(s, "/")
	for i, sg := range segs {
		switch sg {
		case ".":
			segs[i] = "%2E"
		case "..":
			segs[i] = "%2E%2E"
		default:
			segs[i] = url.PathEscape(sg)
		}
	}
	return strings.Join(segs, "/")
}

// RefExists tells if the repository has the ref, for example
// "tags/v1.0" or "heads/main" (an exact match, not a prefix).
func (c *Client) RefExists(ctx context.Context, t Target, ref string) (bool, error) {
	path := fmt.Sprintf("/repos/%s/%s/git/ref/%s", url.PathEscape(t.Owner), url.PathEscape(t.Repo), escapeSegments(ref))
	var out struct {
		Ref string `json:"ref"`
	}
	err := c.do(ctx, t.InstallationID, http.MethodGet, path, nil, &out)
	switch {
	case err == nil:
		return out.Ref == "refs/"+ref, nil
	case IsStatus(err, http.StatusNotFound):
		return false, nil
	}
	return false, err
}
