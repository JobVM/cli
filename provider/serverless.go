// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"time"
)

// ErrFindIncomplete is the error of a Serverless Find that stopped at its
// limit before it read all tasks that can be active. The task of the name
// can exist. A caller that deletes something when no task is active must
// not delete. Other callers can use the old meaning: no task found.
var ErrFindIncomplete = errors.New("serverless: the look-up stopped at its limit; the task can exist")

// ErrCountIncomplete is the error of a ServerlessCounter Active, or of a
// ServerlessPrescaler OpenTasks, that stopped at its limit before it read
// all tasks that can be active. The count is the count of the tasks that
// the call read: the true count can be larger. The license degraded mode
// uses the count that was read and logs a warning (server/license.go
// tells why). The pre-scale raises with it, but does not lower with it.
var ErrCountIncomplete = errors.New("serverless: the count stopped at its limit; more tasks can be active")

// ErrFloorChanged is the error of a ServerlessPrescaler SetFloor when the
// floor is not the value that the caller read. Another writer (another
// controller instance, or the janitor) changed it. SetFloor then changes
// nothing, so that a raise never lowers a higher floor of another
// instance.
var ErrFloorChanged = errors.New("serverless: the floor changed after the read")

// ServerlessShape is one fixed size of a serverless runner with one
// image: a container task with CPU, memory and an image that the platform
// sets per resource (GCP: one Cloud Run service or job for each image and
// shape; a request or an execution cannot change them).
type ServerlessShape struct {
	Name string `json:"name"` // short name, for example "1cpu"
	// Image is the name of the serverless image (label key image=; for
	// example "base", "node" or "python"). Empty means "base" (an install
	// that sets only the Terraform serverless_image).
	Image  string `json:"image,omitempty"`
	Target string `json:"target"` // the platform resource (GCP: projects/P/locations/R/jobs/J or .../services/S)
	// URL is the HTTPS address of a service target (GCP: the Cloud Run
	// service URL). Empty for a job target.
	URL      string  `json:"url,omitempty"`
	CPU      int     `json:"cpu"`       // vCPUs
	MemoryGB float64 `json:"memory_gb"` // memory in GiB
	// PriceHour is the price in USD per hour of the shape, for the cost
	// log. 0: not known.
	PriceHour float64 `json:"price_hour,omitempty"`
}

// ServerlessRequest is one runner in a serverless container task.
type ServerlessRequest struct {
	Shape ServerlessShape
	Name  string // the runner name (launcher.Names)
	// Timeout is the hard limit of the task (labels max-hours).
	Timeout time.Duration
	// Env is the environment of the container for this execution. It
	// has no secret. Run adds the JIT config itself.
	Env map[string]string
}

// ServerlessTask is a task that a Serverless port started.
type ServerlessTask struct {
	ID     string // the platform ID (GCP: the execution resource name)
	Name   string // the runner name
	Active bool   // the task waits or runs
}

// Serverless is the optional port of serverless runners (label key
// runtime=serverless, docs/cloudrun.md). Nil in the Set: the install has
// no serverless runners, and such a job fails with a label error.
type Serverless interface {
	// Shapes returns the sizes of the install, the smallest first.
	Shapes() []ServerlessShape
	// Run starts one task with the JIT config. It returns when the
	// platform accepted the task, not when the task ends. The JIT config
	// must not go into a log.
	Run(ctx context.Context, r ServerlessRequest, jitConfig string) (ServerlessTask, error)
	// Find returns the newest task of the runner name, or nil. An error
	// that wraps ErrFindIncomplete tells that Find did not read all tasks
	// that can be active.
	Find(ctx context.Context, name string) (*ServerlessTask, error)
}

// ServerlessFinder is an optional method of a Serverless port: Find for
// several runner names with a lower time bound. A port that reads all
// tasks page by page (Cloud Run job mode) uses the bound to stop early.
type ServerlessFinder interface {
	// FindSince returns the newest task of each name that it found (a
	// name with no task is not in the map). The caller knows that no
	// task of the names was created before since, so the port can skip
	// the older tasks. A zero since has no bound: FindSince is then Find.
	// An error that wraps ErrFindIncomplete comes with the tasks that it
	// found; a name not in the map can still have a task.
	FindSince(ctx context.Context, names []string, since time.Time) (map[string]*ServerlessTask, error)
}

// ServerlessCounter is an optional method of a Serverless port. The
// license degraded mode (at most 2 runners at the same time for all
// runtimes) uses it. Active returns the number of serverless runners that
// run or wait to start now. It can stop to count at upTo: the caller
// only needs to know if the count is upTo or more. An error that wraps
// ErrCountIncomplete comes with the count of the tasks that Active read;
// other errors have no valid count. A port without this method counts as
// 0 serverless runners.
type ServerlessCounter interface {
	Active(ctx context.Context, upTo int) (int, error)
}

// ServerlessPrescaler is an optional method set of a Serverless port: the
// pre-scale of a burst (docs/design/serverless-prescale.md). The port has
// it only when the install turns the pre-scale on (GCP: Terraform
// serverless_prescale). The controller sets a warm-instance floor for
// each shape from the number of open tasks of that shape.
type ServerlessPrescaler interface {
	// OpenTotal returns the number of tasks that wait or run, for all
	// shapes together. It reads a cheap source (GCP: the queue stats, one
	// get call for each queue, not a list call). The number can be an
	// estimate.
	OpenTotal(ctx context.Context) (int, error)
	// OpenTasks returns the number of tasks that wait or run, for each
	// shape target. A shape with no task is not in the map. It can be
	// expensive (GCP: one list call for each queue). An error that wraps
	// ErrCountIncomplete comes with the counts that it read: a true count
	// can be larger. Other errors also come with a partial map.
	OpenTasks(ctx context.Context) (map[string]int, error)
	// Scaling returns the warm-instance floor of the target that the
	// pre-scale owns, and the largest instance count of the target (0:
	// not known).
	Scaling(ctx context.Context, target string) (floor, max int, err error)
	// SetFloor sets the warm-instance floor of the target from the value
	// from to the value to. When the floor is not from at the time of the
	// write (another writer changed it after the Scaling read), it changes
	// nothing and returns ErrFloorChanged. It does not wait until the
	// platform has the instances.
	SetFloor(ctx context.Context, target string, from, to int) error
}

// There is no Cancel. On Cloud Run, a role on the job allows run and
// list, but not cancel of an execution (measured 2026-11-22); a project
// role would allow the controller to cancel each execution in the
// project. A task without a job stops itself (JOBVM_IDLE_LIMIT). The
// cleanup of a job deletes the runner registration, and the janitor
// deletes the offline registration of a runner with no job
// (server/slrunners.go).

// ImageName returns the image name of the shape; "" is "base".
func (s ServerlessShape) ImageName() string {
	if s.Image == "" {
		return "base"
	}
	return s.Image
}

// Environment keys of a serverless runner container (images/cloudrun).
const (
	ServerlessEnvJIT       = "JOBVM_JIT_CONFIG" // plain; only for tests without a seal key
	ServerlessEnvJITSealed = "JOBVM_JIT_SEALED" // Seal(key, JIT config)
	ServerlessEnvName      = "JOBVM_RUNNER_NAME"
	ServerlessEnvIdleLimit = "JOBVM_IDLE_LIMIT"
)
