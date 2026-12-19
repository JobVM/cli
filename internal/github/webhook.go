// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// VerifySignature checks the X-Hub-Signature-256 header against the body.
func VerifySignature(secret []byte, body []byte, header string) bool {
	sig, ok := strings.CutPrefix(header, "sha256=")
	if !ok || len(secret) == 0 {
		return false
	}
	got, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(got, mac.Sum(nil))
}

// WorkflowJobEvent is the part of the "workflow_job" webhook payload that JobVM reads.
type WorkflowJobEvent struct {
	Action      string `json:"action"` // queued, in_progress, completed, waiting
	WorkflowJob struct {
		ID         int64    `json:"id"`
		RunID      int64    `json:"run_id"`
		Name       string   `json:"name"`
		Labels     []string `json:"labels"`
		RunnerName string   `json:"runner_name"`
		// RunnerID is the ID of the runner that runs the job (in_progress).
		// The swap task checks the runner ID of the VM with it
		// (server/cacheref.go, the cache token binding).
		RunnerID     int64  `json:"runner_id"`
		Conclusion   string `json:"conclusion"`
		HTMLURL      string `json:"html_url"`
		WorkflowName string `json:"workflow_name"`
		RunAttempt   int    `json:"run_attempt"`
		HeadSHA      string `json:"head_sha"`    // the commit of the run (repository config, internal/repoconfig)
		HeadBranch   string `json:"head_branch"` // the branch or tag of the run (the cache write ref)
		// Times for telemetry. GitHub sends null for a time that is not there yet.
		CreatedAt   time.Time `json:"created_at"`
		StartedAt   time.Time `json:"started_at"`
		CompletedAt time.Time `json:"completed_at"`
		// Steps are the steps of the job (the job object of the REST API
		// has them; the webhook docs do not list the fields of the job
		// object). Empty when the payload has none. The insights record
		// them as job.steps (server/runs.go).
		Steps []WorkflowStep `json:"steps"`
	} `json:"workflow_job"`
	Repository struct {
		// ID is the numeric repository ID. The cache token binding
		// compares it with the repository_id claim of the runtime token
		// (internal/cachesign).
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		FullName string `json:"full_name"`
		Private  bool   `json:"private"`
		// DefaultBranch is the default branch of the repository. Only a
		// trusted job of this branch can save a sticky disk
		// (server/stickysave.go).
		DefaultBranch string `json:"default_branch"`
		Owner         struct {
			Login string `json:"login"`
			// ID is the numeric account ID. The license lease lists the
			// covered accounts by this ID (internal/license).
			ID   int64  `json:"id"`
			Type string `json:"type"` // "Organization" or "User"
		} `json:"owner"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	// Sender is the account of the webhook: for a workflow job, the
	// account that started the run in most cases. The insights job facts
	// record its login (docs/design/insights-data-2026-11.md).
	Sender struct {
		Login string `json:"login"`
		// Type is "User", "Bot" or "Organization". The actor kind
		// (internal/actorkind) reads it before the actor setting.
		Type string `json:"type"`
	} `json:"sender"`
}

// WorkflowStep is one step of a workflow job. GitHub writes the times
// with a resolution of 1 s; a step that did not run has no times.
type WorkflowStep struct {
	Name        string    `json:"name"`
	Number      int       `json:"number"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

// Login is an account in a webhook payload.
type Login struct {
	Login string `json:"login"`
	Type  string `json:"type"` // "User", "Bot" or "Organization"
}

// WorkflowRunEvent is the part of the "workflow_run" webhook payload that
// JobVM reads (the run record run.state, server/runs.go). The actions are
// requested, in_progress and completed. The App gets the event with the
// "Actions" repository permission (read or write).
type WorkflowRunEvent struct {
	Action      string `json:"action"`
	WorkflowRun struct {
		ID           int64  `json:"id"`
		Name         string `json:"name"`
		Path         string `json:"path"`
		WorkflowID   int64  `json:"workflow_id"`
		RunNumber    int    `json:"run_number"`
		RunAttempt   int    `json:"run_attempt"`
		Event        string `json:"event"`
		Status       string `json:"status"`
		Conclusion   string `json:"conclusion"`
		HeadSHA      string `json:"head_sha"`
		HeadBranch   string `json:"head_branch"`
		PullRequests []struct {
			Number int `json:"number"`
			// Base is the base branch of the pull request: the start of
			// the commit range of the changed paths (internal/runpaths).
			Base struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			} `json:"base"`
		} `json:"pull_requests"`
		Actor           Login     `json:"actor"`
		TriggeringActor Login     `json:"triggering_actor"`
		CreatedAt       time.Time `json:"created_at"`
		RunStartedAt    time.Time `json:"run_started_at"`
		UpdatedAt       time.Time `json:"updated_at"`
		// HeadRepository is the repository of the head commit. For a pull
		// request from a fork it is the fork.
		HeadRepository struct {
			FullName string `json:"full_name"`
			Fork     bool   `json:"fork"`
		} `json:"head_repository"`
	} `json:"workflow_run"`
	Repository struct {
		Name          string `json:"name"`
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
		Owner         struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

// PushEvent is the part of the "push" webhook payload that JobVM reads
// (cache pre-warm on a push to the default branch, server/prewarm.go).
// The App gets the event with the "Contents: read" repository permission.
type PushEvent struct {
	Ref        string       `json:"ref"`
	Before     string       `json:"before"`
	After      string       `json:"after"`
	Created    bool         `json:"created"`
	Deleted    bool         `json:"deleted"`
	Forced     bool         `json:"forced"`
	Commits    []PushCommit `json:"commits"`
	Repository struct {
		ID            int64  `json:"id"`
		Name          string `json:"name"`
		FullName      string `json:"full_name"`
		Private       bool   `json:"private"`
		DefaultBranch string `json:"default_branch"`
		Owner         struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
			Type  string `json:"type"`
		} `json:"owner"`
	} `json:"repository"`
	Installation struct {
		ID int64 `json:"id"`
	} `json:"installation"`
	Sender Login `json:"sender"`
}

// PushCommit is one commit of a PushEvent.
type PushCommit struct {
	ID       string   `json:"id"`
	Added    []string `json:"added"`
	Removed  []string `json:"removed"`
	Modified []string `json:"modified"`
}

// InstallationEvent is the part of the "installation" and the
// "installation_repositories" webhook payloads that JobVM reads. GitHub
// sends these events to each App, with no subscription. JobVM notes the
// listed repositories for the scan of queued jobs (server/installscan.go).
//
// The "installation" actions are created, deleted, suspend, unsuspend and
// new_permissions_accepted. Repositories has the repositories of the
// installation. GitHub can send it empty, for example for an action
// other than created.
//
// The "installation_repositories" actions are added and removed.
// RepositoriesAdded and RepositoriesRemoved have the changed repositories.
type InstallationEvent struct {
	Action       string `json:"action"`
	Installation struct {
		ID      int64 `json:"id"`
		Account Login `json:"account"`
		// RepositorySelection is "all" or "selected".
		RepositorySelection string `json:"repository_selection"`
	} `json:"installation"`
	Repositories        []InstallationRepo `json:"repositories"`
	RepositoriesAdded   []InstallationRepo `json:"repositories_added"`
	RepositoriesRemoved []InstallationRepo `json:"repositories_removed"`
}

// InstallationRepo is a repository in an InstallationEvent.
type InstallationRepo struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	FullName string `json:"full_name"` // "owner/name"
	Private  bool   `json:"private"`
}
