// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package provider defines the ports of the JobVM controller and the
// registry of its components. See docs/design/providers.md ("Plugin
// contract") and docs/design/components.md.
//
// This package has no cloud SDK imports. A provider is a package
// controller/providers/<name>. It registers a preset (a Factory that
// builds a Set) with Register(KindProvider, name, Factory(f)) in init(),
// and it can register single components of other kinds. A binary
// includes a provider with a blank import.
package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
)

// Deps is what a factory gets from the core.
type Deps struct {
	// Getenv reads one configuration value (os.Getenv in production).
	Getenv func(string) string
	Log    *slog.Logger
	// Tasks serves the /tasks routes of this controller in-process, with
	// the in-process task token. An in-process queue sends its tasks
	// here. It is valid at once; a call waits until the server is ready.
	Tasks http.Handler
}

// Env returns the value of k, or def when it is empty.
func (d Deps) Env(k, def string) string {
	if v := strings.TrimSpace(d.Getenv(k)); v != "" {
		return v
	}
	return def
}

// LaunchDefaults are the launcher settings that depend on the provider.
type LaunchDefaults struct {
	Region  string            // the default region; Zones belong to it (may be empty)
	Regions map[string]Region // other regions for the region= label key
	// Overflow is the ordered list of regions for a job without region=
	// and zone= when all options in Region fail with a quota or capacity
	// error. Each name is a key of Regions. Empty: no overflow.
	Overflow   []string
	Zones      []string // zones or hosts to try, in order
	ImageX64   string   // default image for x64
	ImageArm64 string   // default image for arm64
	// ImageWindows is the default image of a Windows job (x64). Empty:
	// the provider has no Windows images.
	ImageWindows string
	// WindowsLicenseVCPUHour is the Windows license price in USD per
	// vCPU-hour, for the cost estimate. 0: no license price.
	WindowsLicenseVCPUHour float64
	Metadata               map[string]string // extra metadata for each machine (for example the cache settings)
	// FailMachineType is the machine type of a fail runner: a small machine
	// that only fails a job with a clear reason. Empty: the cheapest
	// candidate of the Sizer for cpu=2.
	FailMachineType string
	// CheckIdentity checks one value of the install setting
	// repo_service_accounts (VMRequest.ServiceAccount). Nil: the provider
	// cannot give a machine another identity, and the controller refuses
	// the setting.
	CheckIdentity func(account string) error
}

// Set is the ports of one install. A provider preset fills the fields
// that it implements. A nil optional field means: the feature is off,
// or the core uses a generic adapter (rule 5 of the plugin contract).
type Set struct {
	// Provider is the preset name; Account is the cloud project or
	// account (telemetry resource, App name). Account may be empty.
	Provider string
	Account  string

	Compute    Compute     // required
	Sizer      Sizer       // required
	Pool       PoolCompute // optional: warm pools
	Sticky     StickyStore // optional: sticky disks
	Preemption Preemption  // optional: re-run after a spot preemption
	GuestFacts GuestFacts  // optional: the guest facts of the job end
	Images     ImageInfo   // optional: image arch and image size checks
	// Serverless runs runtime=serverless jobs in container tasks
	// (docs/cloudrun.md). Nil: off; such a job gets a label error.
	Serverless Serverless
	// SealRotation rotates the seal key of the serverless runners
	// (docs/cloudrun.md, "Seal key rotation"). Nil: off.
	SealRotation *SealRotation
	// Advice reads the capacity advice of the cloud for spot VMs
	// (docs/capacity-advice.md). Nil: the launcher uses no advice.
	Advice CapacityAdvisor
	// SpotHistory reads the spot preemption rate and price history of the
	// cloud (docs/capacity-advice.md). Nil: no spot history.
	SpotHistory SpotHistorian
	// Records reads the records of the customer project: NAT and disk
	// metrics, role recommendations (docs/project-records.md). Nil: none.
	Records ProjectRecorder

	// Queue is the task transport. Nil: the in-process queue (one replica).
	Queue Queue
	// TaskAuth checks /tasks calls from Queue and from an external
	// scheduler. Nil: only the in-process token (Deps.Tasks) is accepted.
	TaskAuth TaskAuth
	// BudgetAuth checks POST /budget: the push of the cloud budget
	// notifications (docs/spend-controls.md). Nil: no budget stop.
	BudgetAuth TaskAuth
	// Scheduler runs the janitor. Nil: an external scheduler calls
	// POST /tasks/janitor (Cloud Scheduler).
	Scheduler Scheduler
	// Secrets stores the GitHub App configuration of the setup flow. Optional.
	Secrets Secrets
	// State keeps small shared controller state (the spot flip rule).
	// Nil: the state lives in the memory of each controller instance.
	State StateStore
	// Cache turns on the keyless cache endpoint. Nil: off.
	Cache *CacheKeyless
	// Identity checks the identity tokens of the machines for the
	// controller URL. Nil: no machine identity; the GitLab launch then
	// cannot give a VM its runner token.
	Identity *MachineIdentity
	// JITPull turns on the pull route of the JIT config for VMs that have
	// no private metadata channel. Nil: off.
	JITPull *JITPull

	// Housekeeping runs on each Scheduler tick before the janitor, for
	// work that the provider does itself (for example: delete machines
	// after their maximum run time, when the hypervisor cannot).
	Housekeeping []func(ctx context.Context) error
	Launch       LaunchDefaults
	// Listen is the default listen address (JOBVM_LISTEN overrides it).
	// Empty means ":" + PORT.
	Listen string
	// Close releases the resources of the Set (journal files, clients).
	Close func() error
}

// Factory builds the Set of one provider preset from the configuration.
type Factory func(ctx context.Context, d Deps) (*Set, error)

// Overrides maps a kind to the environment variable that replaces the
// component of the preset (rule 4 of docs/design/components.md).
var Overrides = map[Kind]string{
	KindCompute:   "JOBVM_COMPUTE",
	KindSizer:     "JOBVM_SIZER",
	KindQueue:     "JOBVM_QUEUE",
	KindScheduler: "JOBVM_SCHEDULER",
	KindSecrets:   "JOBVM_SECRETS",
}

// Build makes the Set of a provider preset and then applies the
// overrides: JOBVM_QUEUE=journal, for example, replaces the queue of the
// preset with the registered queue component "journal".
func Build(ctx context.Context, name string, d Deps) (*Set, error) {
	f, err := LookupProvider(name)
	if err != nil {
		return nil, err
	}
	set, err := f(ctx, d)
	if err != nil {
		return nil, fmt.Errorf("provider %s: %w", name, err)
	}
	set.Provider = name
	if err := applyOverrides(ctx, set, d); err != nil {
		if set.Close != nil {
			_ = set.Close()
		}
		return nil, err
	}
	if set.Compute == nil || set.Sizer == nil {
		if set.Close != nil {
			_ = set.Close()
		}
		return nil, fmt.Errorf("provider %s: the set has no Compute or no Sizer", name)
	}
	if set.GuestFacts == nil {
		// A preset can forget this optional port. The GCP preset did, and
		// all job.timeline records then had no guest phases
		// (docs/research/boot-time-2026-11.md).
		set.GuestFacts, _ = set.Compute.(GuestFacts)
	}
	return set, nil
}

func applyOverrides(ctx context.Context, set *Set, d Deps) error {
	for _, kind := range []Kind{KindCompute, KindSizer, KindQueue, KindScheduler, KindSecrets} {
		name := d.Env(Overrides[kind], "")
		if name == "" {
			continue
		}
		c, err := NewComponent(ctx, kind, name, d)
		if err != nil {
			return err
		}
		ok := true
		switch kind {
		case KindCompute:
			var cc Compute
			if cc, ok = c.(Compute); ok {
				set.Compute = cc
				set.Pool, _ = c.(PoolCompute)
				set.Sticky, _ = c.(StickyStore)
				set.Preemption, _ = c.(Preemption)
				set.GuestFacts, _ = c.(GuestFacts)
			}
		case KindSizer:
			set.Sizer, ok = c.(Sizer)
		case KindQueue:
			var q Queue
			if q, ok = c.(Queue); ok {
				set.Queue, set.TaskAuth = q, nil
			}
		case KindScheduler:
			set.Scheduler, ok = c.(Scheduler)
		case KindSecrets:
			set.Secrets, ok = c.(Secrets)
		}
		if !ok {
			return fmt.Errorf("%s %q does not implement the %s port (it is %T)", kind, name, kind, c)
		}
		if cl, isCloser := c.(io.Closer); isCloser {
			prev := set.Close
			set.Close = func() error {
				err := cl.Close()
				if prev != nil {
					err = errors.Join(err, prev())
				}
				return err
			}
		}
		if d.Log != nil {
			d.Log.Info("component override", "kind", kind, "name", name)
		}
	}
	return nil
}

// Components returns the ports of a Set by kind, for health and doctor
// reports. Nil ports are left out.
func (s *Set) Components() map[Kind]any {
	out := map[Kind]any{}
	for k, v := range map[Kind]any{KindCompute: s.Compute, KindSizer: s.Sizer, KindQueue: s.Queue,
		KindScheduler: s.Scheduler, KindSecrets: s.Secrets} {
		if v != nil {
			out[k] = v
		}
	}
	return out
}

// CheckHealth runs Health on each port of the Set that implements it.
func (s *Set) CheckHealth(ctx context.Context) map[Kind]Result {
	out := map[Kind]Result{}
	for k, c := range s.Components() {
		if h, ok := c.(Health); ok {
			out[k] = h.Health(ctx)
		}
	}
	return out
}

// LateHandler is an http.Handler whose target is set later. ServeHTTP
// waits until Set was called or the request context ends. The core uses
// it for Deps.Tasks: a queue can exist before the server.
type LateHandler struct {
	once  sync.Once
	ready chan struct{}
	h     http.Handler
	mu    sync.Mutex
}

func (l *LateHandler) init() { l.once.Do(func() { l.ready = make(chan struct{}) }) }

// Set sets the target. Only the first call counts.
func (l *LateHandler) Set(h http.Handler) {
	l.init()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.h == nil {
		l.h = h
		close(l.ready)
	}
}

// ServeHTTP implements http.Handler.
func (l *LateHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.init()
	select {
	case <-l.ready:
	case <-r.Context().Done():
		http.Error(w, "controller is not ready", http.StatusServiceUnavailable)
		return
	}
	l.mu.Lock()
	h := l.h
	l.mu.Unlock()
	h.ServeHTTP(w, r)
}
