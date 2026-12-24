// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package gitlabtest is a fake GitLab API v4 for tests. It serves the
// calls of internal/gitlab: projects, groups, jobs, the runner create,
// list, reset and delete, the version, the user of the token (GET
// /user), the webhooks, the protected flag of a branch or tag, and merge
// requests. It checks the
// PRIVATE-TOKEN header. contract.go adds the webhook deliveries, the
// runner API and the rate limits. It is not a model of all GitLab rules.
package gitlabtest

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
)

// Job is one job of the fake.
type Job struct {
	ID        int64
	ProjectID int64
	Name      string
	Status    string
	Tags      []string
	CreatedAt time.Time
	// Ref is the branch or tag of the job. Empty: "main".
	Ref string
	// RefIsTag tells that Ref is a Git tag.
	RefIsTag bool
	// Source is the pipeline source. Empty: "push".
	Source   string
	Started  time.Time // zero: null
	Finished time.Time // zero: null
	// RetryOf is the job that a retry of the fake made this job from.
	RetryOf int64
	// Retried tells that a retry of the fake made a new job from this job.
	Retried bool
	// RunnerID is the runner that took the job. 0: no runner (null).
	RunnerID int64
	// User is the user name of the job. A retry gives the new job the user
	// of the API token (Fake.TokenUser), as GitLab does
	// (app/services/ci/clone_job_service.rb).
	User string
	// PipelineID and StageIdx: see Fake.Pipeline. 0: the pipeline 1.
	PipelineID int64
	StageIdx   int
	// Script is the job script for a real gitlab-runner. Trace is the job
	// log that the runner sent.
	Script []string
	Trace  string

	token string // the job token
}

// Request is one request to the fake.
type Request struct {
	Method string
	Route  string // the path with ":id" for the IDs, as in Calls
	Path   string // the escaped path with /api/v4
}

// MR is one merge request of the fake.
type MR struct {
	Source, Target             int64 // the project IDs
	SourceBranch, TargetBranch string
}

// Runner is one runner of the fake.
type Runner struct {
	ID          int64
	Type        string // project_type or group_type
	OwnerID     int64  // the project or the group
	Description string
	Tags        []string
	AccessLevel string
	Token       string
}

// Fake is the fake GitLab. Set the fields before the first request, or
// hold Mu.
type Fake struct {
	Mu       sync.Mutex
	Token    string           // the accepted PRIVATE-TOKEN; empty: all
	Projects map[string]int64 // path -> ID
	Groups   map[string]int64 // full path -> ID
	Jobs     map[int64]*Job
	Runners  map[int64]*Runner
	Hooks    map[string][]gitlab.Hook // "projects/ID" or "groups/ID" -> hooks
	Version  string
	// PerPage is the page size of the lists. 0: the per_page value.
	PerPage int
	// LinkOnly leaves the header X-Next-Page out. The documentation says
	// that gitlab.com can leave out some pagination headers.
	LinkOnly bool
	// Fail answers each request with this status when it is not 0.
	Fail int
	// Calls counts the requests by "METHOD path".
	Calls map[string]int
	// Requests has each request in order.
	Requests []Request
	// TokenUser is the user name of the API token (Token). A retry gives
	// the new job this user.
	TokenUser string
	// TokenUserBot is the field bot of GET /user: the token is a project,
	// group or service account access token.
	TokenUserBot bool
	// Users has the user IDs by user name. A name that is not in the map
	// gets a new ID at its first use.
	Users map[string]int64
	// Files has the repository files: project path -> file path ->
	// content (default branch "main").
	Files map[string]map[string]string
	// Delay is a wait before each answer (race tests). The wait does not
	// hold Mu.
	Delay time.Duration
	// Protected has the protected refs: "PROJECT_ID branch NAME" or
	// "PROJECT_ID tag NAME". Each branch and tag of a job exists; one
	// that is not in the map is not protected. Unknown has the refs that
	// do not exist (404).
	Protected map[string]bool
	Unknown   map[string]bool
	// MRs has the merge requests: "PROJECT_ID IID".
	MRs map[string]MR
	// FailRoute answers the requests of one route ("METHOD path" as in
	// Calls) with this status.
	FailRoute map[string]int
	// CancelTo is the status of a running job after a cancel. Empty:
	// "canceling": GitLab waits for a runner that supports the graceful
	// cancel, and gitlab-runner reports that (network/gitlab.go,
	// CancelGracefully; app/models/concerns/ci/has_status.rb). When the
	// runner is gone, a GitLab cron job ends the job after 30 minutes
	// (app/services/ci/stuck_builds/drop_canceling_service.rb).
	CancelTo string
	// NoRetryCanceling models a GitLab that refuses the retry of a job in
	// the status canceling.
	NoRetryCanceling bool
	// ProjectFields adds fields to the answer of GET /projects/:id, by
	// project ID, for example the fields that only a Maintainer sees.
	ProjectFields map[int64]map[string]any
	// Limits has the calls that are left for a route ("METHOD path" as in
	// Calls). At 0, the fake answers 429 with Retry-After.
	Limits map[string]int

	hookSecret []byte
	hookAt     func() time.Time
	outbox     []Delivery
	nextHook   int64

	next int64
	srv  *httptest.Server
}

// New starts a fake GitLab. Close it with Close.
func New() *Fake {
	f := &Fake{Projects: map[string]int64{}, Groups: map[string]int64{}, Jobs: map[int64]*Job{},
		Runners: map[int64]*Runner{}, Hooks: map[string][]gitlab.Hook{}, Version: "19.1.0", Calls: map[string]int{},
		Files: map[string]map[string]string{}, Protected: map[string]bool{}, Unknown: map[string]bool{}, MRs: map[string]MR{}, FailRoute: map[string]int{}, TokenUser: "api-token-user", Users: map[string]int64{}, next: 1000}
	f.srv = httptest.NewServer(f)
	return f
}

// NewTLS starts a fake GitLab with https (the agent and VMMetadata
// accept only an https URL). Use HTTPClient as the HTTP client.
func NewTLS() *Fake {
	f := New()
	f.srv.Close()
	f.srv = httptest.NewTLSServer(f)
	return f
}

// HTTPClient returns an HTTP client that trusts the fake.
func (f *Fake) HTTPClient() *http.Client { return f.srv.Client() }

// URL is the web URL of the fake (the client adds /api/v4).
func (f *Fake) URL() string { return f.srv.URL }

// Close stops the fake.
func (f *Fake) Close() { f.srv.Close() }

// HasRunner tells if a runner with this description exists.
func (f *Fake) HasRunner(desc string) bool {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	for _, r := range f.Runners {
		if r.Description == desc {
			return true
		}
	}
	return false
}

// Runner returns a copy of the runner with this description, or nil.
func (f *Fake) Runner(desc string) *Runner {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	for _, r := range f.Runners {
		if r.Description == desc {
			c := *r
			return &c
		}
	}
	return nil
}

// Count returns the number of requests "METHOD path".
func (f *Fake) Count(key string) int {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return f.Calls[key]
}

// RequestLog returns a copy of the requests from the index from on.
func (f *Fake) RequestLog(from int) []Request {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if from >= len(f.Requests) {
		return nil
	}
	return slices.Clone(f.Requests[from:])
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func notFound(w http.ResponseWriter, what string) {
	writeJSON(w, http.StatusNotFound, map[string]string{"message": "404 " + what + " Not Found"})
}

// ref resolves a project or group reference (an ID or an escaped path).
func ref(m map[string]int64, s string) (int64, bool) {
	if id, err := strconv.ParseInt(s, 10, 64); err == nil {
		for _, v := range m {
			if v == id {
				return id, true
			}
		}
		return 0, false
	}
	p, _ := url.PathUnescape(s)
	for k, v := range m {
		if strings.EqualFold(k, p) {
			return v, true
		}
	}
	return 0, false
}

func pathOf(m map[string]int64, id int64) string {
	for k, v := range m {
		if v == id {
			return k
		}
	}
	return ""
}

// page cuts a list to the page of the query and sets Link and
// X-Next-Page (lib/gitlab/pagination/offset_header_builder.rb at
// v19.7.0-ee).
func page[T any](f *Fake, w http.ResponseWriter, q url.Values, list []T) []T {
	per := f.PerPage
	if per == 0 {
		per, _ = strconv.Atoi(q.Get("per_page"))
	}
	if per <= 0 {
		per = 20
	}
	p, _ := strconv.Atoi(q.Get("page"))
	if p < 1 {
		p = 1
	}
	start := (p - 1) * per
	if start >= len(list) {
		return []T{}
	}
	end := min(start+per, len(list))
	link := func(rel string, n int) string {
		lq := maps.Clone(q)
		lq.Set("page", strconv.Itoa(n))
		return fmt.Sprintf(`<%s/api/v4/list?%s>; rel="%s"`, f.srv.URL, lq.Encode(), rel)
	}
	links := []string{link("first", 1)}
	if end < len(list) {
		links = append([]string{link("next", p+1)}, links...)
		if !f.LinkOnly {
			w.Header().Set("X-Next-Page", strconv.Itoa(p+1))
		}
	}
	w.Header().Set("Link", strings.Join(links, ", "))
	return list[start:end]
}

// ServeHTTP implements http.Handler.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Mu.Lock()
	if d := f.Delay; d > 0 {
		f.Mu.Unlock()
		time.Sleep(d)
		f.Mu.Lock()
	}
	defer f.Mu.Unlock()
	path := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v4")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	f.Calls[r.Method+" "+routeKey(parts)]++
	f.Requests = append(f.Requests, Request{Method: r.Method, Route: routeKey(parts), Path: r.URL.EscapedPath()})
	if f.Fail != 0 {
		writeJSON(w, f.Fail, map[string]string{"message": "fake failure"})
		return
	}
	if code := f.FailRoute[r.Method+" "+routeKey(parts)]; code != 0 {
		writeJSON(w, code, map[string]string{"message": "fake failure"})
		return
	}
	if f.limited(w, r.Method+" "+routeKey(parts)) || f.runnerAPI(w, r, parts) {
		return
	}
	if f.Token != "" && r.Header.Get("PRIVATE-TOKEN") != f.Token {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"message": "401 Unauthorized"})
		return
	}
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "version":
		writeJSON(w, 200, map[string]string{"version": f.Version, "revision": "fake"})
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "user":
		writeJSON(w, 200, map[string]any{"id": f.userID(f.TokenUser), "username": f.TokenUser, "bot": f.TokenUserBot})
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "projects":
		id, ok := ref(f.Projects, parts[1])
		if !ok {
			notFound(w, "Project")
			return
		}
		writeJSON(w, 200, f.projectJSON(id))
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "groups" && parts[2] == "projects":
		gid, ok := ref(f.Groups, parts[1])
		if !ok {
			notFound(w, "Group")
			return
		}
		prefix := strings.ToLower(pathOf(f.Groups, gid)) + "/"
		var list []map[string]any
		for _, id := range slices.Sorted(maps.Values(f.Projects)) {
			if strings.HasPrefix(strings.ToLower(pathOf(f.Projects, id)), prefix) {
				list = append(list, f.projectJSON(id))
			}
		}
		writeJSON(w, 200, page(f, w, q, list))
	case r.Method == http.MethodGet && len(parts) == 6 && parts[0] == "projects" && parts[2] == "repository" && parts[3] == "files" && parts[5] == "raw":
		id, ok := ref(f.Projects, parts[1])
		name, _ := url.PathUnescape(parts[4])
		content, found := f.Files[pathOf(f.Projects, id)][name]
		if !ok || !found || q.Get("ref") != "main" {
			notFound(w, "File")
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, content)
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "groups":
		id, ok := ref(f.Groups, parts[1])
		if !ok {
			notFound(w, "Group")
			return
		}
		writeJSON(w, 200, map[string]any{"id": id, "full_path": pathOf(f.Groups, id)})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "projects" && parts[2] == "jobs":
		pid, ok := ref(f.Projects, parts[1])
		if !ok {
			notFound(w, "Project")
			return
		}
		scope := q["scope[]"]
		var list []map[string]any
		ids := slices.Sorted(maps.Keys(f.Jobs))
		slices.Reverse(ids) // ID order, newest first
		for _, id := range ids {
			j := f.Jobs[id]
			if j.ProjectID != pid || (len(scope) > 0 && !slices.Contains(scope, j.Status)) {
				continue
			}
			list = append(list, f.jobJSON(j))
		}
		writeJSON(w, 200, page(f, w, q, list))
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "projects" && parts[2] == "jobs":
		pid, ok := ref(f.Projects, parts[1])
		jid, _ := strconv.ParseInt(parts[3], 10, 64)
		j := f.Jobs[jid]
		if !ok || j == nil || j.ProjectID != pid {
			notFound(w, "Job")
			return
		}
		writeJSON(w, 200, f.jobJSON(j))
	case r.Method == http.MethodGet && len(parts) == 5 && parts[0] == "projects" && parts[2] == "repository" && (parts[3] == "branches" || parts[3] == "tags"):
		pid, ok := ref(f.Projects, parts[1])
		name, _ := url.PathUnescape(parts[4])
		kind := "branch"
		if parts[3] == "tags" {
			kind = "tag"
		}
		key := fmt.Sprintf("%d %s %s", pid, kind, name)
		// The ref of a merge request pipeline is not a branch.
		if !ok || f.Unknown[key] || strings.HasPrefix(name, "refs/") {
			notFound(w, strings.ToUpper(kind[:1])+kind[1:])
			return
		}
		writeJSON(w, 200, map[string]any{"name": name, "protected": f.Protected[key]})
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "projects" && parts[2] == "merge_requests":
		pid, ok := ref(f.Projects, parts[1])
		iid, _ := strconv.ParseInt(parts[3], 10, 64)
		m, found := f.MRs[fmt.Sprintf("%d %d", pid, iid)]
		if !ok || !found {
			notFound(w, "Merge Request")
			return
		}
		writeJSON(w, 200, map[string]any{"iid": iid, "source_project_id": m.Source, "target_project_id": m.Target,
			"source_branch": m.SourceBranch, "target_branch": m.TargetBranch})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[2] == "hooks":
		m := f.Projects
		if parts[0] == "groups" {
			m = f.Groups
		}
		id, ok := ref(m, parts[1])
		if !ok {
			notFound(w, "Hooks")
			return
		}
		hs := f.Hooks[fmt.Sprintf("%s/%d", parts[0], id)]
		if hs == nil {
			hs = []gitlab.Hook{}
		}
		writeJSON(w, 200, hs)
	case r.Method == http.MethodGet && len(parts) == 3 && parts[2] == "runners":
		m, typ := f.Projects, "project_type"
		if parts[0] == "groups" {
			m, typ = f.Groups, "group_type"
		}
		id, ok := ref(m, parts[1])
		if !ok {
			notFound(w, "Runners")
			return
		}
		var list []map[string]any
		for _, rid := range slices.Sorted(maps.Keys(f.Runners)) {
			rn := f.Runners[rid]
			// The group list has the runners of the ancestor groups too
			// (app/models/ci/runner.rb, group_or_instance_wide).
			own := rn.OwnerID == id || (typ == "group_type" &&
				strings.HasPrefix(strings.ToLower(pathOf(f.Groups, id)), strings.ToLower(pathOf(f.Groups, rn.OwnerID))+"/"))
			if rn.Type != typ || !own || (q.Get("type") != "" && q.Get("type") != rn.Type) {
				continue
			}
			list = append(list, map[string]any{"id": rn.ID, "description": rn.Description, "runner_type": rn.Type})
		}
		writeJSON(w, 200, page(f, w, q, list))
	case r.Method == http.MethodPost && path == "/user/runners":
		var in struct {
			RunnerType  string `json:"runner_type"`
			ProjectID   int64  `json:"project_id"`
			GroupID     int64  `json:"group_id"`
			Description string `json:"description"`
			TagList     string `json:"tag_list"`
			AccessLevel string `json:"access_level"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeJSON(w, 400, map[string]string{"message": "bad json"})
			return
		}
		owner := in.ProjectID
		if in.RunnerType == "group_type" {
			owner = in.GroupID
		}
		if owner == 0 {
			writeJSON(w, 400, map[string]string{"error": "project_id or group_id is missing"})
			return
		}
		f.next++
		rn := &Runner{ID: f.next, Type: in.RunnerType, OwnerID: owner, Description: in.Description,
			Tags: strings.Split(in.TagList, ","), AccessLevel: in.AccessLevel, Token: fmt.Sprintf("glrt-fake%d", f.next)}
		f.Runners[rn.ID] = rn
		writeJSON(w, 201, map[string]any{"id": rn.ID, "token": rn.Token, "token_expires_at": nil})
	case r.Method == http.MethodPost && len(parts) == 3 && parts[0] == "runners" && parts[2] == "reset_authentication_token":
		id, _ := strconv.ParseInt(parts[1], 10, 64)
		rn := f.Runners[id]
		if rn == nil {
			notFound(w, "Runner")
			return
		}
		f.next++
		rn.Token = fmt.Sprintf("glrt-reset%d", f.next)
		writeJSON(w, 201, map[string]any{"token": rn.Token, "token_expires_at": nil})
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "runners":
		var list []map[string]any
		for _, rid := range slices.Sorted(maps.Keys(f.Runners)) {
			rn := f.Runners[rid]
			if q.Get("type") != "" && q.Get("type") != rn.Type {
				continue
			}
			list = append(list, map[string]any{"id": rn.ID, "description": rn.Description, "runner_type": rn.Type})
		}
		writeJSON(w, 200, page(f, w, q, list))
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "runners":
		id, _ := strconv.ParseInt(parts[1], 10, 64)
		rn := f.Runners[id]
		if rn == nil {
			notFound(w, "Runner")
			return
		}
		projects, groups := []map[string]any{}, []map[string]any{}
		if rn.Type == "group_type" {
			groups = append(groups, map[string]any{"id": rn.OwnerID, "web_url": f.URL() + "/groups/" + pathOf(f.Groups, rn.OwnerID), "name": pathOf(f.Groups, rn.OwnerID)})
		} else if p := pathOf(f.Projects, rn.OwnerID); p != "" {
			projects = append(projects, map[string]any{"id": rn.OwnerID, "path_with_namespace": p})
		}
		writeJSON(w, 200, map[string]any{"id": rn.ID, "description": rn.Description, "runner_type": rn.Type,
			"tag_list": rn.Tags, "projects": projects, "groups": groups, "access_level": rn.AccessLevel})
	case r.Method == http.MethodPut && len(parts) == 2 && parts[0] == "runners":
		// lib/api/ci/runners.rb, "Update a runner"
		id, _ := strconv.ParseInt(parts[1], 10, 64)
		rn := f.Runners[id]
		if rn == nil {
			notFound(w, "Runner")
			return
		}
		var in struct {
			AccessLevel string `json:"access_level"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || (in.AccessLevel != "ref_protected" && in.AccessLevel != "not_protected") {
			writeJSON(w, 400, map[string]string{"error": "access_level does not have a valid value"})
			return
		}
		rn.AccessLevel = in.AccessLevel
		writeJSON(w, 200, map[string]any{"id": rn.ID, "description": rn.Description, "runner_type": rn.Type, "access_level": rn.AccessLevel})
	case r.Method == http.MethodPost && len(parts) == 5 && parts[0] == "projects" && parts[2] == "jobs" && (parts[4] == "cancel" || parts[4] == "retry"):
		pid, ok := ref(f.Projects, parts[1])
		jid, _ := strconv.ParseInt(parts[3], 10, 64)
		j := f.Jobs[jid]
		if !ok || j == nil || j.ProjectID != pid {
			notFound(w, "Job")
			return
		}
		if parts[4] == "cancel" {
			switch j.Status {
			case "created", "pending":
				f.end(j, "canceled")
			case "running":
				if f.CancelTo == "canceled" {
					f.end(j, "canceled")
				} else {
					j.Status = "canceling"
					f.hook(j)
				}
			}
			writeJSON(w, 201, f.jobJSON(j))
			return
		}
		// app/models/ci/processable.rb, retryable?
		if !slices.Contains([]string{"success", "failed", "canceled", "canceling"}, j.Status) || j.Retried ||
			(j.Status == "canceling" && f.NoRetryCanceling) {
			writeJSON(w, 403, map[string]string{"message": "403 Forbidden - Job is not retryable"})
			return
		}
		f.next++
		nj := *j
		nj.ID, nj.Status, nj.Started, nj.Finished, nj.RetryOf, nj.Retried, nj.CreatedAt = f.next, "pending", time.Time{}, time.Time{}, j.ID, false, time.Now()
		nj.RunnerID, nj.User, nj.token, nj.Trace = 0, f.TokenUser, "", ""
		j.Retried = true
		f.Jobs[nj.ID] = &nj
		f.hook(&nj)
		writeJSON(w, 201, f.jobJSON(&nj))
	case r.Method == http.MethodDelete && len(parts) == 2 && parts[0] == "runners":
		id, _ := strconv.ParseInt(parts[1], 10, 64)
		if f.Runners[id] == nil {
			notFound(w, "Runner")
			return
		}
		delete(f.Runners, id)
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, 404, map[string]string{"error": "404 Not Found (fake: " + r.Method + " " + path + ")"})
	}
}

func (f *Fake) projectJSON(id int64) map[string]any {
	p := pathOf(f.Projects, id)
	m := map[string]any{"id": id, "path_with_namespace": p, "web_url": f.URL() + "/" + p, "default_branch": "main"}
	maps.Copy(m, f.ProjectFields[id])
	return m
}

func (f *Fake) jobJSON(j *Job) map[string]any {
	p := pathOf(f.Projects, j.ProjectID)
	tags := j.Tags
	if tags == nil {
		tags = []string{}
	}
	source := j.Source
	if source == "" {
		source = "push"
	}
	ts := func(t time.Time) any {
		if t.IsZero() {
			return nil
		}
		return t.UTC().Format(time.RFC3339Nano)
	}
	var runner, user any
	if j.RunnerID != 0 {
		desc := ""
		if rn := f.Runners[j.RunnerID]; rn != nil {
			desc = rn.Description
		}
		runner = map[string]any{"id": j.RunnerID, "description": desc}
	}
	if j.User != "" {
		user = map[string]any{"id": f.userID(j.User), "username": j.User}
	}
	return map[string]any{"id": j.ID, "name": j.Name, "status": j.Status, "stage": "test", "ref": j.ref(), "tag": j.RefIsTag,
		"tag_list": tags, "runner": runner, "user": user,
		"web_url": fmt.Sprintf("%s/%s/-/jobs/%d", f.URL(), p, j.ID), "created_at": j.CreatedAt.UTC().Format(time.RFC3339Nano),
		"started_at": ts(j.Started), "finished_at": ts(j.Finished),
		"pipeline": map[string]any{"id": j.pipeline(), "project_id": j.ProjectID, "source": source}}
}

// userID returns the ID of a user name. Hold Mu.
func (f *Fake) userID(name string) int64 {
	if f.Users == nil {
		f.Users = map[string]int64{}
	}
	id, ok := f.Users[name]
	if !ok {
		// A range of its own: the job and runner IDs do not change.
		id = 500000 + int64(len(f.Users)) + 1
		f.Users[name] = id
	}
	return id
}

// routeKey replaces the IDs and paths of a request path with ":id".
func routeKey(parts []string) string {
	out := make([]string, len(parts))
	for i, p := range parts {
		switch {
		case i == 1 && (parts[0] == "projects" || parts[0] == "groups" || parts[0] == "runners"):
			out[i] = ":id"
		case i == 1 && parts[0] == "jobs" && p != "request":
			out[i] = ":job_id"
		case i == 3 && parts[0] == "projects" && parts[2] == "jobs":
			out[i] = ":job_id"
		case i == 3 && parts[0] == "projects" && parts[2] == "merge_requests":
			out[i] = ":iid"
		case i == 4 && parts[0] == "projects" && parts[2] == "repository" && (parts[3] == "branches" || parts[3] == "tags"):
			out[i] = ":name"
		default:
			out[i] = p
		}
	}
	return "/" + strings.Join(out, "/")
}
