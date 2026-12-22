// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package gitlabtest

// The contract part of the fake: the pipelines with stages, the Job Hook
// deliveries, the runner API (the calls of gitlab-runner) and the rate
// limits. The rules come from the GitLab documentation and source at the
// tag v19.7.0-ee, and from gitlab-runner v19.5.3. Each rule names its
// file. The example payloads of the documentation are in payloads/
// (payloads/SOURCE.txt).
//
// The fake is a model. A pass proves that JobVM agrees with these files.
// It does not prove that JobVM works with a real GitLab.

import (
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/gitlab"
)

//go:embed payloads/*.json
var payloads embed.FS

// Payload returns an example payload of the GitLab documentation, for
// example "job_hook".
func Payload(name string) []byte {
	b, err := payloads.ReadFile("payloads/" + name + ".json")
	if err != nil {
		panic(err)
	}
	return b
}

func example(name string) map[string]any {
	var m map[string]any
	if err := json.Unmarshal(Payload(name), &m); err != nil {
		panic(name + ": " + err.Error())
	}
	return m
}

// Delivery is one webhook request that the fake wants to send.
type Delivery struct {
	JobID  int64
	Status string // build_status
	Header http.Header
	Body   []byte
}

// Hooked starts to record the Job Hook of each status change, signed with
// the signing token secret. Take reads them. at is the time of the
// signature.
func (f *Fake) Hooked(secret string, at func() time.Time) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.hookSecret, f.hookAt = []byte(secret), at
}

// Take returns the deliveries since the last call, oldest first. GitLab
// does not send a delivery again after a failed HTTP answer
// (app/services/web_hook_service.rb), so a test loses one when it does
// not post it.
func (f *Fake) Take() []Delivery {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	out := f.outbox
	f.outbox = nil
	return out
}

// hook records the Job Hook of the status of j. Hold Mu.
// (app/models/ci/build.rb: after_create and each transition call
// execute_hooks; lib/gitlab/data_builder/build.rb makes the body.)
func (f *Fake) hook(j *Job) {
	if f.hookAt == nil {
		return
	}
	now := f.hookAt()
	path := pathOf(f.Projects, j.ProjectID)
	b := example("job_hook")
	const form = "2006-01-02T15:04:05.000Z"
	ts := func(t time.Time) any {
		if t.IsZero() {
			return nil
		}
		return t.UTC().Format(form)
	}
	b["ref"], b["tag"] = j.ref(), j.RefIsTag
	b["build_id"], b["build_name"], b["build_status"] = j.ID, j.Name, j.Status
	b["build_created_at"], b["build_started_at"], b["build_finished_at"] = ts(j.CreatedAt), ts(j.Started), ts(j.Finished)
	b["build_status_changed_at"] = ts(now)
	b["pipeline_id"], b["project_id"], b["project_name"] = j.pipeline(), j.ProjectID, strings.ReplaceAll(path, "/", " / ")
	b["retries_count"] = 0
	b["runner"] = nil
	if rn := f.Runners[j.RunnerID]; rn != nil {
		b["runner"] = map[string]any{"id": rn.ID, "description": rn.Description, "runner_type": rn.Type, "active": true, "is_shared": false, "tags": rn.Tags}
	}
	p := b["project"].(map[string]any)
	p["id"], p["path_with_namespace"], p["web_url"] = j.ProjectID, path, f.URL()+"/"+path
	b["source_pipeline"] = nil
	body, _ := json.Marshal(b)
	f.nextHook++
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", f.nextHook)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set(gitlab.HeaderEvent, gitlab.EventJob)
	h.Set(gitlab.HeaderID, id)
	h.Set("Idempotency-Key", id)
	h.Set(gitlab.HeaderTimestamp, strconv.FormatInt(now.Unix(), 10))
	h.Set(gitlab.HeaderSignature, gitlab.Sign(f.hookSecret, id, now, body))
	f.outbox = append(f.outbox, Delivery{JobID: j.ID, Status: j.Status, Header: h, Body: body})
}

func (j *Job) ref() string {
	if j.Ref == "" {
		return "main"
	}
	return j.Ref
}

func (j *Job) pipeline() int64 {
	if j.PipelineID == 0 {
		return 1
	}
	return j.PipelineID
}

// Pipeline adds the jobs of one new pipeline. Each job starts as
// created. The jobs of the first stage become pending at once; the jobs
// of a later stage become pending when each job of the stages before it
// ended with success (Job.StageIdx).
func (f *Fake) Pipeline(jobs ...*Job) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.next++
	for _, j := range jobs {
		j.PipelineID, j.Status = f.next, "created"
		if j.Name == "" {
			j.Name = "test"
		}
		f.Jobs[j.ID] = j
		f.hook(j)
	}
	f.advance(f.next)
}

// advance makes the ready jobs of a pipeline pending. Hold Mu.
func (f *Fake) advance(pipeline int64) {
	first := -1
	var ids []int64
	for id, j := range f.Jobs {
		if j.PipelineID != pipeline || j.Retried || j.Status == "success" {
			continue
		}
		ids = append(ids, id)
		if first < 0 || j.StageIdx < first {
			first = j.StageIdx
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		if j := f.Jobs[id]; j.StageIdx == first && j.Status == "created" {
			j.Status = "pending"
			f.hook(j)
		}
	}
}

// end gives a job its last status. Hold Mu.
func (f *Fake) end(j *Job, status string) {
	j.Status, j.Finished = status, f.clock()
	f.hook(j)
	if status == "success" {
		f.advance(j.pipeline())
	}
}

func (f *Fake) clock() time.Time {
	if f.hookAt != nil {
		return f.hookAt()
	}
	return time.Now()
}

// protected tells if GitLab gives the job to a ref_protected runner
// (app/models/ci/pipeline.rb, protected_ref? and
// protected_for_merge_request?). Hold Mu.
func (f *Fake) protected(j *Job) bool {
	kind := "branch"
	if j.RefIsTag {
		kind = "tag"
	}
	name, isMR := strings.CutPrefix(j.ref(), "refs/merge-requests/")
	if !isMR {
		return f.Protected[fmt.Sprintf("%d %s %s", j.ProjectID, kind, j.ref())]
	}
	iid, _, _ := strings.Cut(name, "/")
	m, ok := f.MRs[fmt.Sprintf("%d %s", j.ProjectID, iid)]
	return ok && f.ProjectFields[j.ProjectID]["protect_merge_request_pipelines"] != false && m.Source == m.Target &&
		f.Protected[fmt.Sprintf("%d branch %s", j.ProjectID, m.SourceBranch)] &&
		f.Protected[fmt.Sprintf("%d branch %s", j.ProjectID, m.TargetBranch)]
}

// canTake tells if the queue of GitLab gives the job to the runner
// (app/services/ci/queue/build_queue_service.rb). Hold Mu.
func (f *Fake) canTake(rn *Runner, j *Job) bool {
	if j.Status != "pending" {
		return false
	}
	path := strings.ToLower(pathOf(f.Projects, j.ProjectID))
	switch {
	case rn.Type == "project_type" && rn.OwnerID != j.ProjectID,
		rn.Type == "group_type" && !strings.HasPrefix(path, strings.ToLower(pathOf(f.Groups, rn.OwnerID))+"/"),
		rn.AccessLevel == "ref_protected" && !f.protected(j),
		len(j.Tags) == 0: // JobVM runners have run_untagged false
		return false
	}
	for _, t := range j.Tags {
		if !slices.Contains(rn.Tags, t) {
			return false
		}
	}
	return true
}

// limited answers 429 when the rate limit of the route is used up
// (app/services/ci/retry_job_service.rb, lib/api/ci/jobs.rb). Hold Mu.
func (f *Fake) limited(w http.ResponseWriter, route string) bool {
	n, ok := f.Limits[route]
	if !ok {
		return false
	}
	if n > 0 {
		f.Limits[route] = n - 1
		return false
	}
	w.Header().Set("Retry-After", "60")
	writeJSON(w, http.StatusTooManyRequests, map[string]any{"message": map[string]string{
		"error": "This endpoint has been requested too many times. Try again later."}})
	return true
}

// runnerAPI serves the calls of gitlab-runner. They use the runner token
// or the job token, not PRIVATE-TOKEN. It returns false for another
// route. Hold Mu. (lib/api/ci/runner.rb)
func (f *Fake) runnerAPI(w http.ResponseWriter, r *http.Request, parts []string) bool {
	if len(parts) < 2 || parts[0] != "jobs" {
		return false
	}
	switch {
	case r.Method == http.MethodPost && parts[1] == "request" && len(parts) == 2:
		var in struct {
			Token string `json:"token"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in)
		var rn *Runner
		for _, x := range f.Runners {
			if in.Token != "" && x.Token == in.Token {
				rn = x
			}
		}
		if rn == nil {
			writeJSON(w, http.StatusForbidden, map[string]string{"message": "403 Forbidden"})
			return true
		}
		for _, id := range slices.Sorted(maps.Keys(f.Jobs)) {
			j := f.Jobs[id]
			if !f.canTake(rn, j) {
				continue
			}
			j.Status, j.Started, j.RunnerID = "running", f.clock(), rn.ID
			f.next++
			j.token = fmt.Sprintf("glcbt-fake%d", f.next)
			f.hook(j)
			writeJSON(w, http.StatusCreated, f.jobRequestJSON(j))
			return true
		}
		w.Header().Set("X-GitLab-Last-Update", "fake")
		w.WriteHeader(http.StatusNoContent)
		return true
	case r.Method == http.MethodPut && len(parts) == 2, r.Method == http.MethodPatch && len(parts) == 3 && parts[2] == "trace":
		id, _ := strconv.ParseInt(parts[1], 10, 64)
		j := f.Jobs[id]
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		var in struct {
			Token string `json:"token"`
			State string `json:"state"`
		}
		in.Token = r.Header.Get("JOB-TOKEN")
		if r.Method == http.MethodPut {
			_ = json.Unmarshal(body, &in)
		}
		if j == nil || j.token == "" || in.Token != j.token {
			writeJSON(w, http.StatusForbidden, map[string]string{"message": "403 Forbidden"})
			return true
		}
		if j.Status != "running" && j.Status != "canceling" {
			w.Header().Set("Job-Status", j.Status)
			writeJSON(w, http.StatusForbidden, map[string]string{"message": "403 Forbidden  - Job is not processing on runner"})
			return true
		}
		if r.Method == http.MethodPatch {
			j.Trace += string(body)
			w.Header().Set("Range", fmt.Sprintf("0-%d", len(j.Trace)))
			w.Header().Set("Job-Status", j.Status)
			w.Header().Set("X-GitLab-Trace-Update-Interval", "3")
			w.WriteHeader(http.StatusAccepted)
			return true
		}
		switch {
		case j.Status == "canceling" && (in.State == "success" || in.State == "failed"):
			f.end(j, "canceled")
		case in.State == "success" || in.State == "failed":
			f.end(j, in.State)
		}
		w.Header().Set("Job-Status", j.Status)
		writeJSON(w, http.StatusOK, j.Status)
		return true
	}
	return false
}

// jobRequestJSON is the answer of POST /jobs/request
// (lib/api/entities/ci/job_request/). Hold Mu.
func (f *Fake) jobRequestJSON(j *Job) map[string]any {
	path := pathOf(f.Projects, j.ProjectID)
	const sha = "2293ada6b400935a1378653304eaf6221e0fdb8f"
	v := func(k, val string) map[string]any {
		return map[string]any{"key": k, "value": val, "public": true, "masked": false}
	}
	script := j.Script
	if script == nil {
		script = []string{"true"}
	}
	return map[string]any{
		"id": j.ID, "token": j.token, "allow_git_fetch": true,
		"job_info": map[string]any{"id": j.ID, "name": j.Name, "stage": "test", "project_id": j.ProjectID, "project_name": path[strings.LastIndex(path, "/")+1:],
			"project_full_path": path, "namespace_id": 7, "root_namespace_id": 7, "organization_id": 1, "pipeline_id": j.pipeline(),
			"time_in_queue_seconds": 1, "project_jobs_running_on_instance_runners_count": "0", "queue_size": 1, "user_id": 3},
		"git_info": map[string]any{"repo_url": f.URL() + "/" + path + ".git", "ref": j.ref(), "sha": sha, "before_sha": strings.Repeat("0", 40),
			"ref_type": "branch", "refspecs": []string{"+refs/heads/*:refs/remotes/origin/*"}, "depth": 20, "protected": f.protected(j), "repo_object_format": "sha1"},
		"runner_info": map[string]any{"timeout": 3600, "runner_session_url": nil},
		"variables": []map[string]any{v("CI_JOB_ID", strconv.FormatInt(j.ID, 10)), v("CI_PROJECT_ID", strconv.FormatInt(j.ProjectID, 10)),
			v("CI_PROJECT_PATH", path), v("CI_SERVER_URL", f.URL()), v("GIT_STRATEGY", "none"), v("CI_JOB_NAME", j.Name),
			v("CI_JOB_TOKEN", j.token)},
		"steps":    []map[string]any{{"name": "script", "script": script, "timeout": 3600, "when": "on_success", "allow_failure": false}},
		"hooks":    []any{},
		"image":    nil,
		"services": []any{}, "artifacts": nil, "cache": []any{}, "credentials": []any{}, "dependencies": []any{},
		"features": map[string]any{"trace_sections": true, "failure_reasons": []string{"unknown_failure", "script_failure", "runner_system_failure"}},
	}
}
