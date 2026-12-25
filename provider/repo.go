// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import "context"

// RepoReader is an optional forge port for read calls on a repository and
// its workflow runs. The GitHub forge implements it. The GitLab path of
// the server does not use it. The error of the forge client is not
// wrapped, so a caller can still test the HTTP status of the client.
type RepoReader interface {
	// WorkflowRun returns the event and the repositories of a workflow run.
	WorkflowRun(ctx context.Context, t ForgeTarget, runID int64) (*RunInfo, error)
	// Workflow returns the workflow with this ID.
	Workflow(ctx context.Context, t ForgeTarget, id int64) (*WorkflowInfo, error)
	// RefExists tells if the repository has the ref, for example
	// "tags/v1.0" or "heads/main" (an exact match, not a prefix). A ref
	// that does not exist gives false and no error.
	RefExists(ctx context.Context, t ForgeTarget, ref string) (bool, error)
}

// WorkflowInfo is a workflow of a repository. Name is the name of the
// workflow, not the run name of one run.
type WorkflowInfo struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
}

// RunInfo is the part of a workflow run that the public repository guard
// and the other run readers of the server need.
type RunInfo struct {
	Event string `json:"event"` // push, pull_request, pull_request_target, ...
	// Path is the workflow file of the run, for example
	// ".github/workflows/ci.yml" (the canary label match, server/canary.go).
	Path string `json:"path"`
	// WorkflowID is the ID of the workflow of the run (Workflow).
	WorkflowID int64 `json:"workflow_id"`
	// RunAttempt is the newest attempt of the run (1 for the first
	// attempt). A re-run makes a new attempt (server/rerun.go).
	RunAttempt int `json:"run_attempt"`
	// Status and Conclusion are the run state ("completed", "in_progress",
	// ...) and outcome ("failure", "cancelled", "success", ...).
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	// HeadRepository is the repository of the head commit. For a pull
	// request from a fork, it is the fork. GitHub sends null when the
	// fork is deleted.
	HeadRepository *RunRepo `json:"head_repository"`
	Repository     RunRepo  `json:"repository"`
	// HeadBranch is the branch or the tag of the run (the cache write
	// ref, server/cacheref.go).
	HeadBranch string `json:"head_branch"`
	// PullRequests are the pull requests of the run. GitHub sends an
	// empty list for a pull request from a fork.
	PullRequests []RunPull `json:"pull_requests"`
	// HeadSHA is the head commit of the run. For a pull request run it is
	// the head commit of the pull request (the fork lookup of the cache
	// write ref, server/cacheref.go).
	HeadSHA string `json:"head_sha"`
	// HeadCommit has the time of the head commit (RFC 3339) for the page
	// Re-run. It is a string: a bad value must not stop a launch.
	HeadCommit struct {
		Timestamp string `json:"timestamp"`
	} `json:"head_commit"`
}

// ForkHead tells if the head repository of the run is known and is not
// the repository of the run: a pull request from a fork.
func (r *RunInfo) ForkHead() bool {
	h := r.HeadRepository
	return h != nil && h.ID != 0 && r.Repository.ID != 0 && h.ID != r.Repository.ID
}

// RunPull is one pull request of a workflow run.
type RunPull struct {
	Number int `json:"number"`
	Head   struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

// RunRepo identifies a repository in a workflow run.
type RunRepo struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

// FromOutside tells if code from outside the repository can run in this
// run. This is true for a pull_request_target run, for a pull request from
// a fork, and for a run with no known head repository.
func (r *RunInfo) FromOutside() bool {
	if r.Event == "pull_request_target" {
		return true
	}
	h := r.HeadRepository
	return h == nil || h.ID == 0 || h.ID != r.Repository.ID
}
