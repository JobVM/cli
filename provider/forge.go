// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

// The forge port: the code host that sends jobs and runs the runners
// (GitHub now; GitLab, Bitbucket, Gitea later). See
// docs/research/forges.md. Only GitHub JIT binds one job to one runner,
// so the port does not require it: a forge gives demand (job events per
// label set) and a runner credential with a scope (one job, one label
// set or one machine).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// ForgeTarget selects where a runner registers: one repository or one
// organization (Repo empty).
type ForgeTarget struct {
	Owner          string
	Repo           string
	InstallationID int64 // the credential to use (a GitHub App installation); 0 means the default
	RunnerGroupID  int64 // 0 means the default group
	// WorkFolder is the runner work folder. Empty means the default of the
	// forge. GitHub uses it in the JIT config.
	WorkFolder string
}

// JobEvent is one unit of demand in neutral form: a job that waits for a
// runner with Labels, or a change of its state.
type JobEvent struct {
	Action         string // queued, in_progress, completed, waiting
	JobID          int64
	RunID          int64
	RunAttempt     int
	Owner          string
	Repo           string
	InstallationID int64
	// ProjectID is the numeric project of the job on a forge that has one
	// (GitLab project_id). 0 for GitHub.
	ProjectID  int64
	Labels     []string
	RunnerName string
	Workflow   string
	Conclusion string
	URL        string
	Created    time.Time
	Started    time.Time
	Completed  time.Time
}

// ErrNotJobEvent tells that a valid webhook is not a job event (ping, push, ...).
var ErrNotJobEvent = errors.New("forge: not a job event")

// ErrBadSignature tells that a webhook signature does not match the secret.
var ErrBadSignature = errors.New("forge: bad webhook signature")

// DemandSource turns a webhook into a job event. A forge with no job
// webhook (Bitbucket) polls instead; that is a later, separate port.
type DemandSource interface {
	// ParseWebhook checks the signature with secret and returns the job
	// event. It returns ErrBadSignature or ErrNotJobEvent when they apply.
	ParseWebhook(h http.Header, body, secret []byte) (*JobEvent, error)
}

// CredentialScope tells what a runner credential serves.
type CredentialScope string

// The credential scopes.
const (
	ScopeJob      CredentialScope = "job"      // exactly one job (GitHub JIT)
	ScopeLabelSet CredentialScope = "labelset" // any job of one label set, on many machines (GitLab)
	ScopeMachine  CredentialScope = "machine"  // one machine, any job of its label set
)

// CredentialRequest asks for a runner credential.
type CredentialRequest struct {
	Target ForgeTarget
	Name   string   // the runner name (also the machine name)
	Labels []string // the label set of the runner
	JobID  int64    // the job, for a ScopeJob forge; 0 otherwise
}

// RunnerCredential is what a runner needs to register and take work.
type RunnerCredential struct {
	Scope    CredentialScope
	RunnerID int64  // the registration to delete in Cleanup; 0 when none
	Name     string // the runner name
	Secret   string // opaque; never logged
}

// String implements fmt.Stringer. It never shows the Secret, so that a
// log line or an error with a credential in it leaks nothing (%v, %+v, %s).
func (c RunnerCredential) String() string {
	return fmt.Sprintf("{Scope:%s RunnerID:%d Name:%s Secret:%s}", c.Scope, c.RunnerID, c.Name, redact(c.Secret))
}

// GoString implements fmt.GoStringer (%#v). It never shows the Secret.
func (c RunnerCredential) GoString() string {
	return "provider.RunnerCredential" + c.String()
}

// LogValue implements slog.LogValuer. It never shows the Secret.
func (c RunnerCredential) LogValue() slog.Value {
	return slog.GroupValue(slog.String("scope", string(c.Scope)), slog.Int64("runner_id", c.RunnerID),
		slog.String("name", c.Name), slog.String("secret", redact(c.Secret)))
}

func redact(s string) string {
	if s == "" {
		return "(none)"
	}
	return "(redacted)"
}

// RunnerInfo is one runner registration on the forge, in neutral form.
type RunnerInfo struct {
	ID     int64
	Name   string
	Status string // "online" or "offline"; empty when the forge does not tell
	Busy   bool   // the runner runs a job now; false when the forge does not tell
	Labels []string
}

// Forge is the code host port.
type Forge interface {
	DemandSource
	// RunnerCredential makes or returns the credential for one runner.
	RunnerCredential(ctx context.Context, r CredentialRequest) (*RunnerCredential, error)
	// AgentConfig returns the machine metadata that hands the credential
	// to the agent on the machine (the bootstrap of the runner).
	AgentConfig(c RunnerCredential) map[string]string
	// Cleanup removes the runner registration of a machine that is gone.
	// A missing registration is not an error.
	Cleanup(ctx context.Context, t ForgeTarget, runnerName string) error
	// Runner returns the registration with this exact name, or nil and no
	// error when there is none. The error of the forge client is not
	// wrapped.
	Runner(ctx context.Context, t ForgeTarget, name string) (*RunnerInfo, error)
	// RemoveRunner deletes the registration with this ID. The error of the
	// forge client is not wrapped.
	RemoveRunner(ctx context.Context, t ForgeTarget, id int64) error
}

// CheckedRemover is an optional forge port. RemoveRunnerChecked is
// RemoveRunner that also tells whether the delete removed the registration
// (true) or found it already gone (false, nil error).
type CheckedRemover interface {
	RemoveRunnerChecked(ctx context.Context, t ForgeTarget, id int64) (deleted bool, err error)
}

// JobControl is an optional forge port for the state of one job and for a
// new attempt of it. The GitHub forge implements it. The GitLab path of
// the server does not use it. The error of the forge client is not wrapped.
type JobControl interface {
	// JobStatus returns the status of the job: queued, in_progress,
	// completed, ...
	JobStatus(ctx context.Context, t ForgeTarget, jobID int64) (string, error)
	// RerunJob starts a new attempt of the job.
	RerunJob(ctx context.Context, t ForgeTarget, jobID int64) error
}

// PoolForge is an optional forge port for warm pools (internal/pool). A
// forge other than the default GitHub forge implements it so the pool
// manager can build the creation metadata of a warm pool machine (for
// example, GitLab drops the GitHub cache keys and sets strict isolation).
type PoolForge interface {
	// PoolMetadata returns the creation metadata of a warm pool machine
	// from base. It does not change base. It keeps jobvm-pool and the
	// agent loader keys, and it never returns a credential or a fetch
	// nonce.
	PoolMetadata(base map[string]string) map[string]string
}
