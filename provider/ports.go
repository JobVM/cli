// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

// The other ports: Sizer, Queue, Secrets, Scheduler (scheduler.go) and
// the task authentication.

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jobvm/cli/internal/labels"
)

// Candidate is one machine shape that matches a spec.
type Candidate struct {
	MachineType string // the name that Compute.Insert gets in VMRequest.MachineType
	Family      string
	CPU         int
	RAMGB       float64
	DiskType    string // default boot disk type
	// DiskIOPS and DiskMBps are the provisioned IOPS and throughput
	// (MiB/s) of a Hyperdisk Balanced boot disk (disk=fast on a shape
	// without a local SSD). 0: the disk type default.
	DiskIOPS   int
	DiskMBps   int
	LocalSSDs  int    // local SSD disks (built in or attached)
	AttachSSDs int    // local SSD disks that the request must attach
	GPUType    string // accelerator type to attach; empty for built-in GPUs
	GPUCount   int    // GPUs on the machine (built in or attached)
	NestedVirt bool   // enable nested virtualization
	// ThreadsPerCore is the CPU threads per core of the instance (label
	// smt=off): 1 turns off the second thread of each core, and the guest
	// sees CPU / 2 vCPUs. CPU and the prices stay those of the type: the
	// cloud bills all its vCPUs. 0: the default of the type.
	ThreadsPerCore int
	Price          float64 // USD per hour on-demand; 0 means unknown
	SpotPrice      float64 // USD per hour spot; 0 means unknown
	// DiskGBHour is the price of the boot disk type (DiskType) in USD per
	// GB-hour; 0 means unknown. The cost estimate multiplies it by the disk size.
	DiskGBHour float64
}

// Sizer turns a job spec into the machine shapes to try, the best first.
// Each provider has its own: a cloud has a table of machine types and
// prices, a home lab has the limits of the host.
type Sizer interface {
	// Candidates returns at least one candidate or an error that tells the
	// user what is wrong with the spec. region may be empty (the default).
	Candidates(s labels.Spec, region string) ([]Candidate, error)
}

// Resolve returns the first candidate of a Sizer: the machine type that a
// job with this spec gets when it has capacity.
func Resolve(z Sizer, s labels.Spec) (machineType, diskType string, err error) {
	c, err := z.Candidates(s, "")
	if err != nil {
		return "", "", err
	}
	if len(c) == 0 {
		return "", "", errors.New("sizer: no machine matches the spec")
	}
	return c[0].MachineType, c[0].DiskType, nil
}

// Queue sends a task with a JSON body to a path of the controller.
// The name makes the task unique; a second task with the same name is
// dropped, and Enqueue then returns an error that wraps ErrDuplicate.
type Queue interface {
	Enqueue(ctx context.Context, path, name string, body []byte) error
}

// ErrDuplicate tells that the queue refused a task: a task with the same
// name exists, or it ended a short time ago. Cloud Tasks refuses a used
// name for about 1 h after the task ended; the home-lab queues
// (internal/queue: Journal, Inline) for 1 h too (DefaultDoneTTL). The
// queue made no new task. A caller whose name de-duplicates on purpose
// (a second webhook of one job) treats it as success. A launch path that
// must make a runner logs it and tries again with a new name
// (server/enqueue.go).
var ErrDuplicate = errors.New("queue: a task with this name exists")

// DelayedQueue is an optional Queue method. EnqueueAt sends the task at
// the time at (at once when at is not in the future). A queue that cannot
// delay a task returns ErrNoDelay. The pre-start of later jobs of a run
// uses it (internal/server/prestart.go).
type DelayedQueue interface {
	EnqueueAt(ctx context.Context, path, name string, body []byte, at time.Time) error
}

// ErrNoDelay tells that a queue cannot delay a task.
var ErrNoDelay = errors.New("queue: no delayed tasks")

// TaskLookup is an optional Queue method. TaskPending tells if the task
// with this name waits or runs. A task that ended (done, or dropped after
// its retries) is not pending. The reconciler of queued jobs uses it.
type TaskLookup interface {
	TaskPending(ctx context.Context, name string) (bool, error)
}

// PathTaskLookup is an optional Queue method. TaskPendingPath is
// TaskPending for a task of the path. A queue that puts the tasks of
// some paths in other queues (Cloud Tasks: the completion queues) looks
// in the queue of the path. TaskPending of such a queue looks in the
// launch queues only. The re-run of a run uses it (server/rerun.go).
type PathTaskLookup interface {
	TaskPendingPath(ctx context.Context, path, name string) (bool, error)
}

// TaskAuth checks that a /tasks request comes from the queue or the
// scheduler of the install.
type TaskAuth func(r *http.Request) error

// ErrSecretNotFound tells that a secret has no value.
var ErrSecretNotFound = errors.New("secrets: not found")

// Secrets reads and writes named secrets: the GitHub App configuration of
// the setup flow and the GitHub credentials. The name format belongs to
// the provider (GCP: "projects/P/secrets/S" or "S"; file: a file name).
type Secrets interface {
	// Read returns the newest value. A missing secret gives ErrSecretNotFound.
	Read(ctx context.Context, name string) ([]byte, error)
	// Write stores a new value (a new version where the store has versions).
	Write(ctx context.Context, name string, value []byte) error
}

// ErrSecretExists tells that a secret with this name exists already.
var ErrSecretExists = errors.New("secrets: exists")

// SecretAdmin is an optional part of a Secrets store: a store that makes
// and deletes named secrets. The GitLab token store uses it: one secret
// for each tag set runner (docs/gitlab.md).
type SecretAdmin interface {
	Secrets
	// Create makes a secret with no value. An existing secret gives
	// ErrSecretExists (wrapped). labels can be nil.
	Create(ctx context.Context, name string, labels map[string]string) error
	// Delete deletes a secret and all its values. A missing secret is not
	// an error.
	Delete(ctx context.Context, name string) error
}

// Scheduler calls tick at a fixed interval until ctx ends. The core uses
// it for the janitor. Cloud installs use Cloud Scheduler instead and set
// no Scheduler.
type Scheduler interface {
	Run(ctx context.Context, tick func(ctx context.Context))
}
