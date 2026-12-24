// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

// Forge adapts the GitHub client to the neutral forge port
// (provider.Forge). The server asks the port for the runner credential, the
// runner registrations, the job status and the repository reads
// (server/forge.go). The other calls of the server are GitHub only.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jobvm/cli/provider"
)

// MetaJITConfig is the machine metadata key that carries the JIT config.
const MetaJITConfig = "jobvm-jit-config"

// RunnerAPI is the part of the GitHub client that Forge uses. *Client
// implements it. The server GitHub interface contains it, so the server
// can build a Forge from its own client.
type RunnerAPI interface {
	GenerateJITConfig(ctx context.Context, t Target, name string, labels []string) (*JITConfig, error)
	FindRunner(ctx context.Context, t Target, name string) (*Runner, error)
	DeleteRunner(ctx context.Context, t Target, id int64) error
}

var _ RunnerAPI = (*Client)(nil)

// Forge implements provider.Forge with a Client. GitHub credentials have
// the scope "job": a JIT config serves exactly one job.
type Forge struct {
	Client RunnerAPI
}

var _ provider.Forge = Forge{}

func target(t provider.ForgeTarget) Target {
	return Target{Owner: t.Owner, Repo: t.Repo, InstallationID: t.InstallationID, RunnerGroupID: t.RunnerGroupID, WorkFolder: t.WorkFolder}
}

// ParseWebhook implements provider.DemandSource for the "workflow_job"
// event. The server reads the full event (Webhook.WorkflowJob): the fork
// rules, the cache and the insights need fields that JobEvent does not have.
func (Forge) ParseWebhook(h http.Header, body, secret []byte) (*provider.JobEvent, error) {
	d, err := OpenWebhook(h, body, secret)
	if err != nil {
		return nil, err
	}
	if d.Event != EventWorkflowJob {
		return nil, fmt.Errorf("%w: %s", provider.ErrNotJobEvent, d.Event)
	}
	ev, err := d.WorkflowJob()
	if err != nil {
		return nil, err
	}
	j := ev.WorkflowJob
	return &provider.JobEvent{
		Action: ev.Action, JobID: j.ID, RunID: j.RunID, RunAttempt: j.RunAttempt,
		Owner: ev.Repository.Owner.Login, Repo: ev.Repository.Name, InstallationID: ev.Installation.ID,
		Labels: j.Labels, RunnerName: j.RunnerName, Workflow: j.WorkflowName, Conclusion: j.Conclusion,
		URL: j.HTMLURL, Created: j.CreatedAt, Started: j.StartedAt, Completed: j.CompletedAt,
	}, nil
}

// RunnerCredential implements provider.Forge with a JIT config.
func (f Forge) RunnerCredential(ctx context.Context, r provider.CredentialRequest) (*provider.RunnerCredential, error) {
	c, err := f.Client.GenerateJITConfig(ctx, target(r.Target), r.Name, r.Labels)
	if err != nil {
		return nil, err
	}
	return &provider.RunnerCredential{Scope: provider.ScopeJob, RunnerID: c.Runner.ID, Name: c.Runner.Name, Secret: c.EncodedJITConfig}, nil
}

// AgentConfig implements provider.Forge: the agent reads jobvm-jit-config.
func (Forge) AgentConfig(c provider.RunnerCredential) map[string]string {
	return map[string]string{MetaJITConfig: c.Secret}
}

// ForgeTarget converts a GitHub target to the neutral forge target.
func ForgeTarget(t Target) provider.ForgeTarget {
	return provider.ForgeTarget{Owner: t.Owner, Repo: t.Repo, InstallationID: t.InstallationID, RunnerGroupID: t.RunnerGroupID, WorkFolder: t.WorkFolder}
}

// Cleanup implements provider.Forge. It deletes the runner with this name.
func (f Forge) Cleanup(ctx context.Context, t provider.ForgeTarget, runnerName string) error {
	r, err := f.Client.FindRunner(ctx, target(t), runnerName)
	if err != nil || r == nil {
		return err
	}
	return f.Client.DeleteRunner(ctx, target(t), r.ID)
}

// Runner implements provider.Forge. It returns the registration with this
// name, or nil. The error of the client is not wrapped.
func (f Forge) Runner(ctx context.Context, t provider.ForgeTarget, name string) (*provider.RunnerInfo, error) {
	r, err := f.Client.FindRunner(ctx, target(t), name)
	if err != nil || r == nil {
		return nil, err
	}
	return RunnerInfo(*r), nil
}

// RunnerInfo converts a GitHub runner to the neutral runner.
func RunnerInfo(r Runner) *provider.RunnerInfo {
	return &provider.RunnerInfo{ID: r.ID, Name: r.Name, Status: r.Status, Busy: r.Busy, Labels: r.LabelNames()}
}

// RemoveRunner implements provider.Forge. The error of the client is not
// wrapped.
func (f Forge) RemoveRunner(ctx context.Context, t provider.ForgeTarget, id int64) error {
	return f.Client.DeleteRunner(ctx, target(t), id)
}

// checkedDeleter is the part of the client that tells whether a delete
// removed the registration (HTTP 404: no).
type checkedDeleter interface {
	DeleteRunnerChecked(ctx context.Context, t Target, id int64) (deleted bool, err error)
}

var (
	_ provider.CheckedRemover = Forge{}
	_ checkedDeleter          = (*Client)(nil)
)

// RemoveRunnerChecked implements provider.CheckedRemover. A client with no
// checked delete gives deleted true when the delete has no error.
func (f Forge) RemoveRunnerChecked(ctx context.Context, t provider.ForgeTarget, id int64) (bool, error) {
	if dc, ok := f.Client.(checkedDeleter); ok {
		return dc.DeleteRunnerChecked(ctx, target(t), id)
	}
	err := f.Client.DeleteRunner(ctx, target(t), id)
	return err == nil, err
}

// jobAPI is the part of the client that reads and reruns one job.
type jobAPI interface {
	JobStatus(ctx context.Context, t Target, jobID int64) (string, error)
	RerunJob(ctx context.Context, t Target, jobID int64) error
}

var (
	_ provider.JobControl = Forge{}
	_ jobAPI              = (*Client)(nil)
)

// errNoJobAPI tells that the client of the Forge cannot read or rerun a job.
var errNoJobAPI = errors.New("github: the client has no job calls")

// JobStatus implements provider.JobControl. The error of the client is not
// wrapped.
func (f Forge) JobStatus(ctx context.Context, t provider.ForgeTarget, jobID int64) (string, error) {
	j, ok := f.Client.(jobAPI)
	if !ok {
		return "", errNoJobAPI
	}
	return j.JobStatus(ctx, target(t), jobID)
}

// RerunJob implements provider.JobControl. The error of the client is not
// wrapped.
func (f Forge) RerunJob(ctx context.Context, t provider.ForgeTarget, jobID int64) error {
	j, ok := f.Client.(jobAPI)
	if !ok {
		return errNoJobAPI
	}
	return j.RerunJob(ctx, target(t), jobID)
}

// repoAPI is the part of the client that reads a workflow run, a workflow
// and a ref.
type repoAPI interface {
	WorkflowRun(ctx context.Context, t Target, runID int64) (*RunInfo, error)
	Workflow(ctx context.Context, t Target, id int64) (*WorkflowInfo, error)
	RefExists(ctx context.Context, t Target, ref string) (bool, error)
}

var (
	_ provider.RepoReader = Forge{}
	_ repoAPI             = (*Client)(nil)
)

// errNoRepoAPI tells that the client of the Forge cannot read a run, a
// workflow or a ref.
var errNoRepoAPI = errors.New("github: the client has no repository read calls")

// WorkflowRun implements provider.RepoReader. The error of the client is
// not wrapped.
func (f Forge) WorkflowRun(ctx context.Context, t provider.ForgeTarget, runID int64) (*provider.RunInfo, error) {
	r, ok := f.Client.(repoAPI)
	if !ok {
		return nil, errNoRepoAPI
	}
	return r.WorkflowRun(ctx, target(t), runID)
}

// Workflow implements provider.RepoReader. The error of the client is not
// wrapped.
func (f Forge) Workflow(ctx context.Context, t provider.ForgeTarget, id int64) (*provider.WorkflowInfo, error) {
	r, ok := f.Client.(repoAPI)
	if !ok {
		return nil, errNoRepoAPI
	}
	return r.Workflow(ctx, target(t), id)
}

// RefExists implements provider.RepoReader. The error of the client is not
// wrapped.
func (f Forge) RefExists(ctx context.Context, t provider.ForgeTarget, ref string) (bool, error) {
	r, ok := f.Client.(repoAPI)
	if !ok {
		return false, errNoRepoAPI
	}
	return r.RefExists(ctx, target(t), ref)
}
