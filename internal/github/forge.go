// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package github

// Forge adapts the GitHub client to the neutral forge port
// (provider.Forge). GitHub is the only forge today. The server still
// calls the Client directly; the port exists so that GitLab or Bitbucket
// can be added as a new package (docs/research/forges.md).

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/jobvm/cli/provider"
)

// MetaJITConfig is the machine metadata key that carries the JIT config.
const MetaJITConfig = "jobvm-jit-config"

// Forge implements provider.Forge with a Client. GitHub credentials have
// the scope "job": a JIT config serves exactly one job.
type Forge struct {
	Client *Client
}

var _ provider.Forge = Forge{}

func target(t provider.ForgeTarget) Target {
	return Target{Owner: t.Owner, Repo: t.Repo, InstallationID: t.InstallationID, RunnerGroupID: t.RunnerGroupID}
}

// ParseWebhook implements provider.DemandSource for the "workflow_job" event.
func (Forge) ParseWebhook(h http.Header, body, secret []byte) (*provider.JobEvent, error) {
	if !VerifySignature(secret, body, h.Get("X-Hub-Signature-256")) {
		return nil, provider.ErrBadSignature
	}
	if e := h.Get("X-GitHub-Event"); e != "workflow_job" {
		return nil, fmt.Errorf("%w: %s", provider.ErrNotJobEvent, e)
	}
	var ev WorkflowJobEvent
	if err := json.Unmarshal(body, &ev); err != nil {
		return nil, fmt.Errorf("github: webhook json: %w", err)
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

// Cleanup implements provider.Forge. It deletes the runner with this name.
func (f Forge) Cleanup(ctx context.Context, t provider.ForgeTarget, runnerName string) error {
	r, err := f.Client.FindRunner(ctx, target(t), runnerName)
	if err != nil || r == nil {
		return err
	}
	return f.Client.DeleteRunner(ctx, target(t), r.ID)
}
