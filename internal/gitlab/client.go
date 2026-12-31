// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package gitlab is the GitLab forge adapter (provider.Forge) and a small
// REST client for the GitLab API v4. It is a preview: no part of it ran
// against a real GitLab. The controller launches a VM for a GitLab job
// only with the setting gitlab.launch (docs/gitlab.md).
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
	// RetryAfter is the header Retry-After of the answer (429). 0: none.
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	return fmt.Sprintf("gitlab: %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

// IsNotFound tells if err is a 404 answer.
func IsNotFound(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// IsForbidden tells if err is a 403 answer of the GitLab API.
func IsForbidden(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusForbidden
}

// IsRateLimited tells if err is a 429 answer of the GitLab API.
func IsRateLimited(err error) bool {
	var e *APIError
	return errors.As(err, &e) && e.Status == http.StatusTooManyRequests
}

// retryAfter reads the header Retry-After: a number of seconds
// (https://docs.gitlab.com/user/gitlab_com/rate_limits/).
func retryAfter(h http.Header) time.Duration {
	n, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After")))
	if err != nil || n < 0 || n > int((24*time.Hour).Seconds()) {
		return 0
	}
	return time.Duration(n) * time.Second
}

// nextPage returns the page after this one, or "". It reads the header
// X-Next-Page, else the link rel="next" of the header Link. GitLab tells
// clients to use the Link header, and gitlab.com can leave out some of the
// other headers (https://docs.gitlab.com/api/rest/, "Pagination"). A next
// link without a page number (a keyset link) is an error: the end of the
// list would be a wrong answer.
func nextPage(h http.Header) (string, error) {
	if p := h.Get("X-Next-Page"); p != "" {
		return p, nil
	}
	for _, l := range strings.Split(strings.Join(h.Values("Link"), ","), ",") {
		target, params, ok := strings.Cut(l, ">")
		_, raw, open := strings.Cut(target, "<")
		if !ok || !open || !strings.Contains(params, `rel="next"`) {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u.Query().Get("page") != "" {
			return u.Query().Get("page"), nil
		}
		return "", errors.New("gitlab: the next link of a list has no page number")
	}
	return "", nil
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
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if resp.StatusCode/100 != 2 {
		return resp.Header, &APIError{Method: method, Path: path, Status: resp.StatusCode, Message: apiMessage(data), RetryAfter: retryAfter(resp.Header)}
	}
	if readErr != nil && out != nil {
		// A cut answer: a raw file must not look complete.
		return resp.Header, fmt.Errorf("gitlab: %s %s: read the answer: %w", method, path, readErr)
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

func escapePathSeg(s string) string {
	switch s {
	case ".":
		return "%2E"
	case "..":
		return "%2E%2E"
	}
	return url.PathEscape(s)
}

// ProjectRef returns the API path part of a project: a numeric ID as it
// is, a path ("group/sub/name") URL-encoded.
func ProjectRef(p string) string {
	if !strings.HasPrefix(p, "+") {
		if _, err := strconv.ParseInt(p, 10, 64); err == nil {
			return p
		}
	}
	return escapePathSeg(p)
}

// Job is the part of a GitLab job that JobVM reads.
type Job struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Stage  string `json:"stage"`
	Ref    string `json:"ref"`
	// Tag is true when Ref is a Git tag, not a branch.
	Tag        bool       `json:"tag"`
	TagList    []string   `json:"tag_list"`
	WebURL     string     `json:"web_url"`
	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	Pipeline   struct {
		ID        int64 `json:"id"`
		ProjectID int64 `json:"project_id"`
		// Source is the pipeline source, for example push or
		// merge_request_event. The job itself has no such field.
		Source string `json:"source"`
	} `json:"pipeline"`
	// Runner is the runner that took the job. Nil: no runner took it.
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
	// access token. GET /user and the user of a job answer have the
	// field (lib/api/entities/user.rb at v19.7.0-ee).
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
// jobs. more is true when GitLab has more pages. With an error, the jobs
// of the pages before the error are in the list.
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
		if page, err = nextPage(h); err != nil {
			return jobs, false, err
		}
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
	// ForkPipelines tells that a member can run the pipeline of a fork
	// merge request in this project. ProtectMRPipelines tells that a merge
	// request pipeline of protected branches can use protected runners
	// (GitLab 18.10 or later). Nil: the token user has no Maintainer role
	// (lib/api/entities/project.rb at v19.7.0-ee), or an older GitLab.
	ForkPipelines      *bool `json:"ci_allow_fork_pipelines_to_run_in_parent_project"`
	ProtectMRPipelines *bool `json:"protect_merge_request_pipelines"`
	// MergedResults tells that the project has merged results pipelines.
	// Nil: the plan of the project does not have them
	// (ee/lib/ee/api/entities/project.rb at v19.7.0-ee).
	MergedResults *bool `json:"merge_pipelines_enabled"`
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
		if page, err = nextPage(h); err != nil {
			return list, false, err
		}
		if page == "" {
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
	if _, err := c.do(ctx, http.MethodGet, "/projects/"+ProjectRef(project)+"/repository/files/"+escapePathSeg(path)+"/raw", q, nil, &b); err != nil {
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
	path := fmt.Sprintf("/projects/%s/repository/%s/%s", ProjectRef(project), kind, escapePathSeg(ref))
	if _, err := c.do(ctx, http.MethodGet, path, nil, nil, &out); err != nil {
		return false, err
	}
	return out.Protected, nil
}

// MergeRequest is the part of a merge request that JobVM reads.
type MergeRequest struct {
	IID             int64  `json:"iid"`
	SourceProjectID int64  `json:"source_project_id"`
	TargetProjectID int64  `json:"target_project_id"`
	SourceBranch    string `json:"source_branch"`
	TargetBranch    string `json:"target_branch"`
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

// accessProtected is the access level of a runner that takes only the jobs
// of protected branches and tags.
const accessProtected = "ref_protected"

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
		"access_level": accessProtected,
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
// this type only. GitLab adds the runners of the ancestor groups to the
// list of a group (lib/api/ci/runners.rb at v19.7.0-ee,
// group_or_instance_wide). For a subgroup, Runners removes them: it reads
// each runner with a JobVM name (GET /runners/:id) and keeps those of the
// group. So a list of a subgroup has only runners with a JobVM name.
func (c *Client) Runners(ctx context.Context, t RunnerType, ref string) ([]RunnerInfo, error) {
	list, err := c.listRunners(ctx, t, ref)
	if err != nil || t != GroupRunner || !strings.Contains(ref, "/") {
		return list, err
	}
	var out []RunnerInfo
	var group int64
	for _, r := range list {
		if !strings.HasPrefix(r.Description, "jobvm-") {
			continue
		}
		if group == 0 {
			g, err := c.Group(ctx, ref)
			if err != nil {
				return nil, err
			}
			group = g.ID
		}
		d, err := c.Runner(ctx, r.ID)
		if IsNotFound(err) || IsForbidden(err) {
			continue // gone, or a runner of an ancestor that the token user cannot read
		}
		if err != nil {
			return nil, err
		}
		for _, g := range d.Groups {
			if g.ID == group {
				out = append(out, r)
				break
			}
		}
	}
	return out, nil
}

func (c *Client) listRunners(ctx context.Context, t RunnerType, ref string) ([]RunnerInfo, error) {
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
		if page, err = nextPage(h); err != nil {
			return out, err
		}
		if page == "" {
			return out, nil
		}
	}
	// Not a short list: the caller makes a second runner for a name that
	// is not in the list.
	return nil, fmt.Errorf("gitlab: the runner list of %s has more than %d pages", ref, maxRunnerPages)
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
	AccessLevel string   `json:"access_level"` // ref_protected or not_protected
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
// The field groups of a group runner has the groups that the token user
// can see (lib/api/entities/ci/runner_details.rb at v19.7.0-ee; the
// GitLab API page does not show it).
func (c *Client) Runner(ctx context.Context, id int64) (*RunnerDetail, error) {
	var r RunnerDetail
	if _, err := c.do(ctx, http.MethodGet, fmt.Sprintf("/runners/%d", id), nil, nil, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// ProtectRunner sets the access level ref_protected of a runner (PUT
// /runners/:id). The token needs the scope manage_runner.
func (c *Client) ProtectRunner(ctx context.Context, id int64) error {
	var r RunnerDetail
	if _, err := c.do(ctx, http.MethodPut, fmt.Sprintf("/runners/%d", id), nil, map[string]any{"access_level": accessProtected}, &r); err != nil {
		return err
	}
	if r.AccessLevel != accessProtected {
		return fmt.Errorf("gitlab: runner %d: access level %q after the update, want %s", id, r.AccessLevel, accessProtected)
	}
	return nil
}

// OwnRunners lists the runners of this type that the token user can see
// (GET /runners?type=TYPE), at most maxRunnerPages pages. The list items
// have no tags; read them with Runner. more is true when the page limit
// cut the list. The list has the project runners of the projects where
// the token user has the Maintainer role, and the group runners of the
// groups where it has the Owner role (app/models/user.rb at v19.7.0-ee,
// ci_available_runners).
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
		if page, err = nextPage(h); err != nil {
			return out, false, err
		}
		if page == "" {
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
// the new job. The token needs the scope api. GitLab retries a job with
// the status success, failed, canceled or canceling, not a job that runs
// (app/models/ci/processable.rb at v19.7.0-ee, retryable?).
func (c *Client) RetryJob(ctx context.Context, project string, jobID int64) (*Job, error) {
	var j Job
	if _, err := c.do(ctx, http.MethodPost, fmt.Sprintf("/projects/%s/jobs/%d/retry", ProjectRef(project), jobID), nil, nil, &j); err != nil {
		return nil, err
	}
	return &j, nil
}
