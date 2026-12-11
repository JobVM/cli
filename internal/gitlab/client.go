// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package gitlab is the GitLab forge adapter (provider.Forge) and a small
// REST client for the GitLab API v4. It is a preview: phase 1 of
// docs/design/gitlab-runners-2026-11.md. The controller reads jobs and
// records decision events. It does not launch a VM for a GitLab job yet.
//
// The client never puts the API token into an error text or a log line.
package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultURL is the GitLab web URL when the setting has none.
const DefaultURL = "https://gitlab.com"

// Token is a GitLab access token. Its text forms never show the value.
type Token string

// String implements fmt.Stringer. It never shows the value.
func (t Token) String() string { return redact(string(t)) }

// GoString implements fmt.GoStringer (%#v). It never shows the value.
func (t Token) GoString() string { return "gitlab.Token(" + redact(string(t)) + ")" }

// LogValue implements slog.LogValuer. It never shows the value.
func (t Token) LogValue() slog.Value { return slog.StringValue(redact(string(t))) }

func redact(s string) string {
	if s == "" {
		return "(none)"
	}
	return "(redacted)"
}

// Client calls the GitLab REST API v4.
type Client struct {
	// BaseURL is the GitLab web URL, for example https://gitlab.com or
	// https://gitlab.example.com. The client adds /api/v4. Empty: DefaultURL.
	BaseURL string
	// Token is a group, project or personal access token. Scopes: read_api
	// for the job reads; create_runner and manage_runner for the runner
	// calls (RunnerCredential, Cleanup).
	Token Token
	// HTTP is the HTTP client. Nil: a client with a 30 s time limit.
	HTTP *http.Client
}

// APIError is a non-2xx answer of the GitLab API.
type APIError struct {
	Method  string
	Path    string // the path without the query
	Status  int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("gitlab: %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

// IsNotFound tells if err is a 404 answer.
func IsNotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// Web returns the web URL without a trailing slash.
func (c *Client) Web() string {
	if c == nil || c.BaseURL == "" {
		return DefaultURL
	}
	return strings.TrimRight(c.BaseURL, "/")
}

// maxAnswer is the largest answer body that the client reads.
const maxAnswer = 8 << 20

// do sends one request. in is a JSON body or nil. It decodes a 2xx
// answer into out (when out is not nil) and returns the headers.
func (c *Client) do(ctx context.Context, method, path string, q url.Values, in, out any) (http.Header, error) {
	u := c.Web() + "/api/v4" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if c.Token != "" {
		req.Header.Set("PRIVATE-TOKEN", string(c.Token))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "jobvm-controller")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	var hc http.Client
	if c.HTTP != nil {
		hc = *c.HTTP
	} else {
		hc.Timeout = 30 * time.Second
	}
	// Go keeps a custom header such as PRIVATE-TOKEN on a redirect to any
	// host. So the client follows a redirect only to the same scheme and
	// host; another redirect gives the 3xx answer (an APIError).
	hc.CheckRedirect = sameOrigin
	resp, err := hc.Do(req)
	if err != nil {
		// The error of the HTTP client has the URL, not the token.
		return nil, fmt.Errorf("gitlab: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if resp.StatusCode/100 != 2 {
		return resp.Header, &APIError{Method: method, Path: path, Status: resp.StatusCode, Message: apiMessage(data)}
	}
	if raw, ok := out.(*[]byte); ok {
		*raw = data
		return resp.Header, nil
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.Header, fmt.Errorf("gitlab: %s %s: bad JSON: %w", method, path, err)
		}
	}
	return resp.Header, nil
}

// sameOrigin is the redirect rule of the client: at most 10 redirects,
// each to the scheme and the host of the first request.
func sameOrigin(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("gitlab: too many redirects")
	}
	first := via[0].URL
	if req.URL.Scheme != first.Scheme || !strings.EqualFold(req.URL.Host, first.Host) {
		return http.ErrUseLastResponse
	}
	return nil
}

// apiMessage returns the message of a GitLab error body, cut to 200 bytes.
func apiMessage(b []byte) string {
	var e struct {
		Message any    `json:"message"`
		Error   string `json:"error"`
	}
	_ = json.Unmarshal(b, &e)
	s := e.Error
	switch m := e.Message.(type) {
	case string:
		s = m
	case nil:
	default:
		if mb, err := json.Marshal(m); err == nil {
			s = string(mb)
		}
	}
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// ProjectRef returns the API path part of a project: a numeric ID as it
// is, a path ("group/sub/name") URL-encoded.
func ProjectRef(p string) string {
	if _, err := strconv.ParseInt(p, 10, 64); err == nil {
		return p
	}
	return url.PathEscape(p)
}

// Job is the part of a GitLab job that JobVM reads.
type Job struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Stage  string `json:"stage"`
	Ref    string `json:"ref"`
	// Tag is true when Ref is a Git tag, not a branch.
	Tag bool `json:"tag"`
	// Source is the pipeline source, for example push or
	// merge_request_event.
	Source     string     `json:"source"`
	TagList    []string   `json:"tag_list"`
	WebURL     string     `json:"web_url"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Pipeline   struct {
		ID        int64 `json:"id"`
		ProjectID int64 `json:"project_id"`
	} `json:"pipeline"`
	// Runner is the runner that took the job. Nil: no runner took it, or
	// the answer has no runner (UNCONFIRMED: the field for a token of a
	// project member; the GitLab docs of the jobs API show it).
	Runner *JobRunner `json:"runner"`
	// User is the user of the job (the user that started the pipeline,
	// or the user of a retry). Nil: the answer has no user.
	User *User `json:"user"`
}

// User is the part of a GitLab user that JobVM reads: the user of a job
// (the field user of the jobs API) or the user of the API token (GET
// /user).
type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	// Bot is true for the bot user of a project, group or service account
	// access token. GET /user has the field (GitLab docs). UNCONFIRMED:
	// the field in the user of a job answer; JobVM does not use it there.
	Bot bool `json:"bot"`
}

// JobRunner is the runner of a job in the jobs API.
type JobRunner struct {
	ID          int64  `json:"id"`
	Description string `json:"description"`
}

// Started returns the start time of the job, or the zero time.
func (j *Job) Started() time.Time {
	if j.StartedAt == nil {
		return time.Time{}
	}
	return *j.StartedAt
}

// Finished returns the end time of the job, or the zero time.
func (j *Job) Finished() time.Time {
	if j.FinishedAt == nil {
		return time.Time{}
	}
	return *j.FinishedAt
}

// Done tells if the job status is a final status: the job ran or will
// not run.
func Done(status string) bool {
	switch status {
	case "success", "failed", "canceled", "skipped", "manual":
		return true
	}
	return false
}

// Job reads one job (GET /projects/:id/jobs/:job_id).
func (c *Client) Job(ctx context.Context, project string, jobID int64) (*Job, error) {
	var j Job
	if _, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/projects/%s/jobs/%d", ProjectRef(project), jobID), nil, nil, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// PendingJobs lists the pending jobs of a project (GET
// /projects/:id/jobs?scope[]=pending), at most maxPages pages of 100
// jobs. more is true when GitLab has more pages.
func (c *Client) PendingJobs(ctx context.Context, project string, maxPages int) (jobs []Job, more bool, err error) {
	if maxPages < 1 {
		maxPages = 1
	}
	page := "1"
	for range maxPages {
		q := url.Values{"scope[]": {"pending"}, "per_page": {"100"}, "page": {page}}
		var list []Job
		h, err := c.do(ctx, http.MethodGet, "/projects/"+ProjectRef(project)+"/jobs", q, nil, &list)
		if err != nil {
			return jobs, false, err
		}
		jobs = append(jobs, list...)
		page = h.Get("X-Next-Page")
		if page == "" {
			return jobs, false, nil
		}
	}
	return jobs, true, nil
}

// Project is the part of a project that JobVM reads.
type Project struct {
	ID                int64  `json:"id"`
	PathWithNamespace string `json:"path_with_namespace"`
	WebURL            string `json:"web_url"`
	DefaultBranch     string `json:"default_branch"`
}

// GroupProjects lists the projects of a group and of its subgroups (GET
// /groups/:id/projects?include_subgroups=true), at most max projects.
// Archived projects are not in the list. more is true when the group has
// more projects. It reads at most max/100 + 2 pages; more is true after
// the last page of that limit.
func (c *Client) GroupProjects(ctx context.Context, group string, max int) (list []Project, more bool, err error) {
	page := "1"
	// A page limit, as in PendingJobs and Runners: a server that sends
	// empty pages with X-Next-Page must not keep the loop running.
	pages := max/100 + 2
	for len(list) < max {
		if pages == 0 {
			return list, true, nil
		}
		pages--
		q := url.Values{"include_subgroups": {"true"}, "archived": {"false"}, "per_page": {"100"}, "page": {page},
			"order_by": {"id"}, "sort": {"asc"}}
		var ps []Project
		h, err := c.do(ctx, http.MethodGet, "/groups/"+ProjectRef(group)+"/projects", q, nil, &ps)
		if err != nil {
			return list, false, err
		}
		list = append(list, ps...)
		if page = h.Get("X-Next-Page"); page == "" {
			break
		}
	}
	if len(list) > max {
		return list[:max], true, nil
	}
	return list, page != "", nil
}

// maxCIFile is the largest CI file that the scan reads.
const maxCIFile = 1 << 20

// RawFile reads one file of a project at a ref (GET
// /projects/:id/repository/files/:path/raw). A missing file is a 404
// APIError (IsNotFound).
func (c *Client) RawFile(ctx context.Context, project, path, ref string) ([]byte, error) {
	var b []byte
	q := url.Values{"ref": {ref}}
	if _, err := c.do(ctx, http.MethodGet, "/projects/"+ProjectRef(project)+"/repository/files/"+url.PathEscape(path)+"/raw", q, nil, &b); err != nil {
		return nil, err
	}
	if len(b) > maxCIFile {
		return nil, fmt.Errorf("gitlab: %s of %s is larger than %d bytes", path, project, maxCIFile)
	}
	return b, nil
}

// Project reads one project by ID or path (GET /projects/:id).
func (c *Client) Project(ctx context.Context, project string) (*Project, error) {
	var p Project
	if _, err := c.do(ctx, http.MethodGet, "/projects/"+ProjectRef(project), nil, nil, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// RefProtected tells if a branch (tag false) or a Git tag (tag true) of
// a project is protected: the field "protected" of GET
// /projects/:id/repository/branches/:branch or
// /projects/:id/repository/tags/:tag_name. A ref that does not exist
// gives an error that IsNotFound accepts.
func (c *Client) RefProtected(ctx context.Context, project, ref string, tag bool) (bool, error) {
	kind := "branches"
	if tag {
		kind = "tags"
	}
	var out struct {
		Protected bool `json:"protected"`
	}
	path := fmt.Sprintf("/projects/%s/repository/%s/%s", ProjectRef(project), kind, url.PathEscape(ref))
	if _, err := c.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return false, err
	}
	return out.Protected, nil
}

// MergeRequest is the part of a merge request that JobVM reads.
type MergeRequest struct {
	IID             int64 `json:"iid"`
	SourceProjectID int64 `json:"source_project_id"`
	TargetProjectID int64 `json:"target_project_id"`
}

// MergeRequest reads one merge request by its IID (GET
// /projects/:id/merge_requests/:merge_request_iid).
func (c *Client) MergeRequest(ctx context.Context, project string, iid int64) (*MergeRequest, error) {
	var m MergeRequest
	if _, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/projects/%s/merge_requests/%d", ProjectRef(project), iid), nil, nil, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// Group is the part of a group that JobVM reads.
type Group struct {
	ID       int64  `json:"id"`
	FullPath string `json:"full_path"`
}

// Group reads one group by ID or path (GET /groups/:id).
func (c *Client) Group(ctx context.Context, group string) (*Group, error) {
	var g Group
	if _, err := c.do(ctx, http.MethodGet, "/groups/"+ProjectRef(group), nil, nil, &g); err != nil {
		return nil, err
	}
	return &g, nil
}

// Version is the answer of GET /version.
type Version struct {
	Version  string `json:"version"`
	Revision string `json:"revision"`
}

// Version reads the GitLab version (GET /version). It needs a token.
func (c *Client) Version(ctx context.Context) (*Version, error) {
	var v Version
	if _, err := c.do(ctx, http.MethodGet, "/version", nil, nil, &v); err != nil {
		return nil, err
	}
	return &v, nil
}

// CurrentUser reads the user of the API token (GET /user). The answer
// has no secret value.
func (c *Client) CurrentUser(ctx context.Context) (*User, error) {
	var u User
	if _, err := c.do(ctx, http.MethodGet, "/user", nil, nil, &u); err != nil {
		return nil, err
	}
	if u.ID == 0 {
		return nil, errors.New("gitlab: GET /user: no user ID in the answer")
	}
	return &u, nil
}

// Hook is the part of a project or group webhook that JobVM reads.
type Hook struct {
	ID                    int64  `json:"id"`
	URL                   string `json:"url"`
	JobEvents             bool   `json:"job_events"`
	EnableSSLVerification bool   `json:"enable_ssl_verification"`
	// AlertStatus is "executable", "disabled" or "temporarily_disabled"
	// on newer GitLab versions; empty on older ones.
	AlertStatus string `json:"alert_status"`
}

// ProjectHooks lists the webhooks of a project (GET /projects/:id/hooks).
// It needs the Maintainer role.
func (c *Client) ProjectHooks(ctx context.Context, project string) ([]Hook, error) {
	var hs []Hook
	_, err := c.do(ctx, http.MethodGet, "/projects/"+ProjectRef(project)+"/hooks", url.Values{"per_page": {"100"}}, nil, &hs)
	return hs, err
}

// GroupHooks lists the webhooks of a group (GET /groups/:id/hooks). It
// needs the Owner role.
func (c *Client) GroupHooks(ctx context.Context, group string) ([]Hook, error) {
	var hs []Hook
	_, err := c.do(ctx, http.MethodGet, "/groups/"+ProjectRef(group)+"/hooks", url.Values{"per_page": {"100"}}, nil, &hs)
	return hs, err
}

// RunnerType is the runner_type of POST /user/runners.
type RunnerType string

// The runner types that JobVM makes.
const (
	ProjectRunner RunnerType = "project_type"
	GroupRunner   RunnerType = "group_type"
)

// RunnerSpec asks for a new runner (POST /user/runners).
type RunnerSpec struct {
	Type      RunnerType
	ProjectID int64 // Type ProjectRunner
	GroupID   int64 // Type GroupRunner
	// Description is the runner name of JobVM. The adapter finds the
	// runner of a tag set by it.
	Description string
	Tags        []string
	// Unprotected lets the runner take jobs of unprotected branches
	// (access_level not_protected). Default: ref_protected (design
	// section 9.1, rule 1).
	Unprotected bool
}

// Runner is a runner with its authentication token. The token shows once.
type Runner struct {
	ID    int64  `json:"id"`
	Token string `json:"token"`
}

// CreateRunner makes a runner and returns its authentication token
// (glrt-). The token needs the scope create_runner. The runner takes
// tagged jobs only (run_untagged false) and is locked to its project.
func (c *Client) CreateRunner(ctx context.Context, s RunnerSpec) (*Runner, error) {
	in := map[string]any{
		"runner_type":  string(s.Type),
		"description":  s.Description,
		"tag_list":     strings.Join(s.Tags, ","),
		"run_untagged": false,
		"locked":       true,
		"access_level": "ref_protected",
	}
	if s.Unprotected {
		in["access_level"] = "not_protected"
	}
	switch s.Type {
	case ProjectRunner:
		in["project_id"] = s.ProjectID
	case GroupRunner:
		in["group_id"] = s.GroupID
	default:
		return nil, fmt.Errorf("gitlab: runner type %q not supported", s.Type)
	}
	var r Runner
	if _, err := c.do(ctx, http.MethodPost, "/user/runners", nil, in, &r); err != nil {
		return nil, err
	}
	if r.ID == 0 || r.Token == "" {
		return nil, errors.New("gitlab: POST /user/runners: no runner ID or no token in the answer")
	}
	return &r, nil
}

// ResetRunnerToken gives the runner a new authentication token (POST
// /runners/:id/reset_authentication_token). The old token stops at once.
func (c *Client) ResetRunnerToken(ctx context.Context, id int64) (string, error) {
	var r struct {
		Token string `json:"token"`
	}
	if _, err := c.do(ctx, http.MethodPost, fmt.Sprintf("/runners/%d/reset_authentication_token", id), nil, nil, &r); err != nil {
		return "", err
	}
	if r.Token == "" {
		return "", fmt.Errorf("gitlab: runner %d: no token in the reset answer", id)
	}
	return r.Token, nil
}

// RunnerInfo is one item of a runner list.
type RunnerInfo struct {
	ID          int64  `json:"id"`
	Description string `json:"description"`
	RunnerType  string `json:"runner_type"`
}

// maxRunnerPages limits the pages of a runner list (100 runners each).
const maxRunnerPages = 10

// Runners lists the project runners (Type ProjectRunner, ref is the
// project) or the group runners (Type GroupRunner, ref is the group) of
// this type only.
func (c *Client) Runners(ctx context.Context, t RunnerType, ref string) ([]RunnerInfo, error) {
	base := "/projects/"
	if t == GroupRunner {
		base = "/groups/"
	}
	var out []RunnerInfo
	page := "1"
	for range maxRunnerPages {
		q := url.Values{"type": {string(t)}, "per_page": {"100"}, "page": {page}}
		var list []RunnerInfo
		h, err := c.do(ctx, http.MethodGet, base+ProjectRef(ref)+"/runners", q, nil, &list)
		if err != nil {
			return out, err
		}
		out = append(out, list...)
		if page = h.Get("X-Next-Page"); page == "" {
			break
		}
	}
	return out, nil
}

// DeleteRunner deletes a runner by ID (DELETE /runners/:id). A missing
// runner is not an error.
func (c *Client) DeleteRunner(ctx context.Context, id int64) error {
	_, err := c.do(ctx, http.MethodDelete, fmt.Sprintf("/runners/%d", id), nil, nil, nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// RunnerDetail is the part of one runner (GET /runners/:id) that the
// runner janitor reads: the tags and the places of the runner.
type RunnerDetail struct {
	ID          int64    `json:"id"`
	Description string   `json:"description"`
	RunnerType  string   `json:"runner_type"`
	TagList     []string `json:"tag_list"`
	Projects    []struct {
		ID                int64  `json:"id"`
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"projects"`
	Groups []struct {
		ID     int64  `json:"id"`
		WebURL string `json:"web_url"`
	} `json:"groups"`
}

// Runner reads one runner (GET /runners/:id). The answer has no token.
// UNCONFIRMED: the field groups of a group runner; the GitLab API page
// that we read shows projects and tag_list, not groups.
func (c *Client) Runner(ctx context.Context, id int64) (*RunnerDetail, error) {
	var r RunnerDetail
	if _, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/runners/%d", id), nil, nil, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// OwnRunners lists the runners of this type that the token user can see
// (GET /runners?type=TYPE), at most maxRunnerPages pages. The list items
// have no tags; read them with Runner. more is true when the page limit
// cut the list. UNCONFIRMED: that the list of a group or project access
// token (a bot user) has the runners of each place where the bot user
// has the Maintainer or the Owner role.
func (c *Client) OwnRunners(ctx context.Context, t RunnerType) (out []RunnerInfo, more bool, err error) {
	page := "1"
	for range maxRunnerPages {
		q := url.Values{"type": {string(t)}, "per_page": {"100"}, "page": {page}}
		var list []RunnerInfo
		h, err := c.do(ctx, http.MethodGet, "/runners", q, nil, &list)
		if err != nil {
			return out, false, err
		}
		out = append(out, list...)
		if page = h.Get("X-Next-Page"); page == "" {
			return out, false, nil
		}
	}
	return out, true, nil
}

// CancelJob cancels a job (POST /projects/:id/jobs/:job_id/cancel). The
// token needs the scope api. It returns the job after the cancel.
func (c *Client) CancelJob(ctx context.Context, project string, jobID int64) (*Job, error) {
	var j Job
	if _, err := c.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%s/jobs/%d/cancel", ProjectRef(project), jobID), nil, nil, &j); err != nil {
		return nil, err
	}
	return &j, nil
}

// RetryJob retries a job (POST /projects/:id/jobs/:job_id/retry). GitLab
// makes a new job with a new ID in the same pipeline, and the answer is
// the new job. The token needs the scope api. GitLab retries a job that
// ended (failed or canceled), not a job that runs.
func (c *Client) RetryJob(ctx context.Context, project string, jobID int64) (*Job, error) {
	var j Job
	if _, err := c.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%s/jobs/%d/retry", ProjectRef(project), jobID), nil, nil, &j); err != nil {
		return nil, err
	}
	return &j, nil
}
