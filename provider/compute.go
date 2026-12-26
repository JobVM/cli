// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package provider

// The compute ports: Compute (required) and the optional PoolCompute,
// StickyStore and Preemption. All arguments and results are plain data,
// so that an out-of-process plugin can serve them over gRPC later.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Errors that a Compute adapter returns. The core checks them with errors.Is.
var (
	// ErrCapacity tells that a zone cannot give the machine now (no spot
	// capacity, no quota, the machine type is not in the zone, or a host
	// limit). The launcher then tries the next zone, type or on-demand.
	ErrCapacity = errors.New("launcher: no capacity")
	// ErrNotOffered tells that the zone does not offer the machine type
	// (or its family) at all, for example t2a in us-east1. An adapter
	// returns it together with ErrCapacity, so that code that knows only
	// ErrCapacity still moves on. It is not a spot stockout: the launcher
	// does not record it for the spot flip rule, and it skips the other
	// requests of the same zone and family.
	ErrNotOffered = errors.New("launcher: machine type not offered in the zone")
	// ErrExists tells that a machine with this name exists already.
	ErrExists = errors.New("launcher: instance exists")
	// ErrTransient tells that the cloud API refused the call for a short
	// time (HTTP 429 or 5xx of the API call, after the retries of the
	// adapter). It is not "no capacity": the launcher records no spot
	// stockout and does not try the next zone; the launch task retries.
	ErrTransient = errors.New("provider: transient cloud API error")
	// ErrRateLimit tells that a call quota of the cloud API is full (HTTP
	// 429). It comes with ErrTransient. It is no sign of an outage: one user
	// of the quota can cause it.
	ErrRateLimit = errors.New("provider: a call quota of the cloud API is full")
	// ErrInsertCanceled tells that the cloud cancelled the insert because
	// a delete of the VM came before the insert ended. Usually the VM ran
	// its job already, and the cleanup of the job deleted it (soak test
	// 2026-11-24). It is not "no capacity": the launcher does not try the
	// next option, and the launch task checks the job again.
	ErrInsertCanceled = errors.New("provider: the insert was cancelled by a delete of the VM")
	// ErrFingerprint tells that another caller changed the machine first
	// (PoolCompute.SetLabels and AddMetadata).
	ErrFingerprint = errors.New("launcher: vm changed by another caller")
)

// SilentZonesError tells that zones of the install did not answer: a lookup
// by name found no machine, or a list is not complete. A machine can be
// there. It wraps ErrTransient. A lookup that must not wait for these zones
// uses SilentZones or launcher.FindAnswered.
//
// A list gives this error together with the machines of the zones that did
// answer. A caller that knows nothing about silent zones stops at the error.
// Another caller uses the list, and it must not take a machine that is only
// missing in a silent zone as gone (InSilentZone).
type SilentZonesError struct{ Zones []string }

func (e *SilentZonesError) Error() string {
	return "provider: no answer from " + strings.Join(e.Zones, ", ") + ": a machine there can exist"
}

func (e *SilentZonesError) Unwrap() error { return ErrTransient }

// SilentZones returns the zones of a SilentZonesError in err, or nil.
func SilentZones(err error) []string {
	var e *SilentZonesError
	if errors.As(err, &e) {
		return e.Zones
	}
	return nil
}

// UnknownZone is the name of a silent zone that the provider does not name.
const UnknownZone = "an unknown zone"

// InSilentZone tells if a machine of zone can be missing in a list with these
// silent zones. zone "": the zone of the machine is not known. A silent name
// can be a region.
func InSilentZone(zone string, silent []string) bool {
	return slices.ContainsFunc(silent, func(s string) bool {
		return zone == "" || s == zone || s == UnknownZone || strings.HasPrefix(zone, s+"-")
	})
}

// QuotaScope tells which other requests a quota error also stops.
type QuotaScope int

// The scopes of a QuotaError.
const (
	// QuotaFamily: all requests of the same machine family in the same
	// region (for example the GCE quota N2D_CPUS).
	QuotaFamily QuotaScope = iota
	// QuotaSpot: all spot requests in the same region (PREEMPTIBLE_CPUS).
	QuotaSpot
	// QuotaRegion: all requests in the same region (for example IN_USE_ADDRESSES).
	QuotaRegion
	// QuotaAll: all requests in all regions (for example CPUS_ALL_REGIONS).
	QuotaAll
)

// QuotaError tells that a quota stops the request. It wraps ErrCapacity,
// so code that knows only ErrCapacity still moves on. The launcher uses
// the scope to skip the other planned requests that the same quota stops.
type QuotaError struct {
	// Metric is the provider quota name, for example N2D_CPUS. For a GCE
	// CPUS_PER_VM_FAMILY error with the dimension vm_family, it is the
	// name of the quota view: C4D_CPUS.
	Metric string
	Region string // the region of the quota; empty for QuotaAll
	Family string // the machine family of the request (QuotaFamily)
	Scope  QuotaScope
	// Limit is the limit of the quota in the provider error; 0: not known.
	Limit float64
	Err   error // the provider error
	// Forecast tells that the quota view of the controller refused the
	// request before an insert (internal/quotaview). The provider did not
	// see the request.
	Forecast bool
}

func (e *QuotaError) Error() string {
	return "quota " + e.Metric + " exceeded: " + e.Err.Error()
}

// Unwrap makes errors.Is(err, ErrCapacity) true.
func (e *QuotaError) Unwrap() []error { return []error{ErrCapacity, e.Err} }

// Stops tells if the quota error also stops the request r.
func (e *QuotaError) Stops(r VMRequest) bool {
	switch e.Scope {
	case QuotaAll:
		return true
	case QuotaRegion:
		return r.Region == e.Region
	case QuotaSpot:
		return r.Region == e.Region && r.Spot
	}
	return r.Region == e.Region && r.Family != "" && r.Family == e.Family
}

// VMRequest is everything that Compute needs to create one runner machine.
type VMRequest struct {
	Name        string
	Region      string // region of Zone
	Zone        string // zone, host or cluster member
	Subnetwork  string // empty means the default network of the provider
	MachineType string // a name from the Sizer of the same provider
	Spot        bool
	DiskGB      int
	DiskType    string
	// DiskIOPS and DiskMBps are the provisioned IOPS and throughput in
	// MiB/s of the boot disk (Hyperdisk Balanced, disk=fast). 0: the
	// default of the disk type.
	DiskIOPS int
	DiskMBps int
	Image    string
	// OlderImage is the reason text when Image is the last image that
	// worked, because the provider refused the newest image of the family
	// (ImageFacts.Older). Empty: the image of the configuration.
	OlderImage  string
	MaxRun      time.Duration
	Metadata    map[string]string
	Labels      map[string]string
	NetworkTags []string // added to the install tags, for example jobvm-ssh
	LocalSSDs   int      // local NVMe SSD disks to attach
	GPUType     string   // accelerator type to attach, for example nvidia-tesla-t4
	GPUCount    int      // accelerators to attach
	NestedVirt  bool     // enable nested virtualization
	// PMU asks for the guest performance monitoring unit (the
	// architectural events: cycles, instructions). The launcher sets it
	// only for a family in launcher.PMUFamilies and a job with the
	// profile part pmu (R10, docs/ebpf.md "CPU counters").
	PMU bool
	// ThreadsPerCore is the CPU threads per core of the machine (label
	// smt=off, Candidate.ThreadsPerCore): 1 gives one thread per core.
	// CPU and HourlyPrice count all vCPUs of the type (the billed
	// vCPUs). 0: the default of the type.
	ThreadsPerCore int
	// Private asks for a machine without an external IP that leaves the
	// network through the fixed egress IPs of the install (label
	// private=true). A provider without external IPs ignores it.
	Private     bool
	Sticky      *StickyDisk
	HourlyPrice float64 // USD per hour from the Sizer; 0 means unknown
	DiskGBHour  float64 // USD per GB-hour of the boot disk from the Sizer; 0 means unknown
	Family      string  // machine family from the Sizer (flip rule, cost labels)
	CPU         int     // vCPUs from the Sizer; 0 means unknown
	// ServiceAccount is the cloud identity of the machine for this job
	// (the install setting repo_service_accounts, docs/cloud-access.md).
	// Empty means the default identity of the install (the runner
	// service account). GCP: a service account e-mail.
	ServiceAccount string
	// Zones, when it has 2 or more zones, asks for one regional insert
	// (RegionalInserter): the provider picks one of these zones, and Zone
	// is only the first of them. The launcher sets it only with the
	// install setting regional_insert. Insert ignores it.
	Zones []string
}

// StickyDisk is a data disk that the machine gets from the newest saved
// copy of its key. See docs/sticky-disks.md.
type StickyDisk struct {
	Key      string // jobvm-sticky label value (hash of owner, repo and name)
	Name     string // name from the label, for example "docker"
	DiskName string // the disk name
	// Source is the provider path of the saved copy (GCP:
	// global/images/NAME, or global/snapshots/NAME for a copy of an older
	// controller). Empty means a new empty disk.
	Source   string
	SizeGB   int
	DiskType string
}

// Instance is a runner machine as Compute reports it.
type Instance struct {
	Name string
	// ID is the unique ID of the machine at the provider. A new machine
	// with the same name gets a new ID. GCP: the numeric instance ID (the
	// identity token has it as google.compute_engine.instance_id). Incus:
	// volatile.uuid. Empty when the provider has no such ID. The keyless
	// cache compares it with provider.VMIdentity.ID (security review
	// 2026-11-22, F-09).
	ID      string
	Zone    string
	Status  string // PROVISIONING, STAGING, RUNNING, STOPPING, TERMINATED, ...
	Created time.Time
	// Started is the last start of the machine (GCE lastStartTimestamp:
	// the machine became RUNNING, about the end of the insert). Zero:
	// not known. The start timeline uses it (internal/jobend).
	Started time.Time
	// Stopped is the last power-off of the machine (GCE
	// lastStopTimestamp, or lastSuspendedTimestamp when it is later).
	// Zero: not known, or the machine never stopped. The janitor keeps a
	// job machine for a grace after the power-off, so that the cleanup
	// of its job comes first (internal/server, poweredOffWait).
	Stopped time.Time
	// NeverStarted is true when the provider knows that the machine never
	// started (GCP: no lastStartTimestamp). A failed insert (a stockout or
	// a quota error) leaves such a VM in STOPPING or TERMINATED for some
	// seconds, while the launch tries the next option with the same name
	// and the same runner registration (stress report, bug 29). False
	// when the provider does not know.
	NeverStarted bool
	Metadata     map[string]string // the jobvm-* metadata, without the JIT config
	// MachineType and Labels are for telemetry (cost and usage by repo).
	MachineType string
	Labels      map[string]string
	// CPUPlatform is the CPU platform of the machine (GCE cpuPlatform,
	// for example "Intel Ice Lake"); empty: not known. PhysicalHost is
	// the physical host ID (GCE resourceStatus.physicalHost); GCE gives
	// it only for some VMs, so it is usually empty. The job end records
	// them (D2 of a study).
	CPUPlatform  string
	PhysicalHost string
	// MaxRun is the max run time of the machine (GCE
	// scheduling.maxRunDuration): the provider deletes the machine at its
	// start plus this time. Zero: no limit, or not known. The janitor
	// uses it for a GitLab VM near its limit (internal/server,
	// gitlabmaxrun.go).
	MaxRun time.Duration
}

// Compute creates, finds, lists and deletes runner machines.
//
// A Compute can also implement optional interfaces. The Set has a field
// for some of them (Pool, Sticky, Preemption). The core finds the others
// with launcher.As, never with a type assertion: the telemetry wrapper
// hides them. Implement one only when the platform supports it:
//
//   - RegionalInserter: one insert for a region; the platform picks the zone.
//   - StoppedLister: a small list of the stopped machines (lost VM check).
//   - NameFinder: all machines with one name (a name in two zones).
//   - ZoneFinder: one machine in a known zone, at a lower price than Find.
//   - Preemption and PreemptionLister: re-run a job after a spot preemption.
//   - GuestFacts: values that the agent writes on the machine.
//   - SerialLog: the end of the console output of a machine.
//     StoppedSerial tells if it also works for a powered-off machine.
//   - ImageInfo: the facts of a boot image.
//   - ImageWarmer: the image warm-up (a disk from the image in each zone).
//   - PoolCompute: warm pools (suspend and resume of ready machines).
//   - StickyStore: sticky disks (a disk copy that the next job gets).
//
// Without one of them, the core turns the feature off. See
// the design notes.
type Compute interface {
	// Insert creates the machine and waits until the create operation ends.
	// It returns ErrCapacity or ErrExists (wrapped) when they apply.
	Insert(ctx context.Context, r VMRequest) error
	// Find returns the machine with this name, or nil. With no machine and
	// a zone that did not answer, it returns a SilentZonesError.
	Find(ctx context.Context, name string) (*Instance, error)
	// List returns all JobVM runner machines (label jobvm=runner).
	List(ctx context.Context) ([]Instance, error)
	// Delete deletes the machine. It does not wait. A missing machine is not an error.
	Delete(ctx context.Context, zone, name string) error
}

// RegionalInserter is an optional Compute method: one insert for a
// region, and the provider picks the zone (GCE: regionInstances.bulkInsert
// with one VM and the target shape ANY_SINGLE_ZONE). zones are the
// allowed zones of the region; the provider uses no other zone.
// InsertRegional returns the zone of the new machine. Errors are as for
// Insert: ErrCapacity (wrapped) means that no allowed zone could give the
// machine. After an unclear error (a time limit, a lost answer, a 5xx),
// the provider looks for the machine by its name in all zones before it
// returns the error: a live machine is a success.
type RegionalInserter interface {
	InsertRegional(ctx context.Context, r VMRequest, zones []string) (zone string, err error)
}

// StoppedLister is an optional Compute method for the lost VM check
// (POST /tasks/lostvm). ListStopped returns the runner machines of this
// install that are not running or starting: the status is not
// PROVISIONING, STAGING or RUNNING. A provider filters in the API, so
// that the call stays small. Without it, the core calls List and filters
// itself.
type StoppedLister interface {
	ListStopped(ctx context.Context) ([]Instance, error)
}

// NameFinder is an optional Compute method: FindAll returns all
// machines with this name, in all zones of the install. Find returns one
// of them only. On a platform where two zones can each have a machine
// with the same name (GCE), implement it. The start mark check before a
// delete (internal/server/runnerstart.go, runnerStartedVM) uses the
// oldest of these machines. Without it, the core uses Find. A zone that
// does not answer gives a SilentZonesError, also when other zones have a
// machine with the name.
type NameFinder interface {
	FindAll(ctx context.Context, name string) ([]Instance, error)
}

// ZoneFinder is an optional Compute method: FindIn reads the machine with
// this name in one zone. It returns nil when the zone has no such
// machine. That answer says nothing about the other zones: a machine of
// the name can be there (a hedge, a retry, a relaunch). Thus the core
// calls it only through launcher.FindKnown and launcher.ReadKnown, which
// use Find or FindAll then. Implement it when Find reads all zones and
// the platform counts a request for each of them (GCE).
//
// An error that wraps ErrTransient tells that the read can work later.
type ZoneFinder interface {
	FindIn(ctx context.Context, zone, name string) (*Instance, error)
}

// Preemption is an optional port: it tells if the provider took a spot
// machine back. Without it, the core never re-runs a job after a preemption.
type Preemption interface {
	// Preempted tells if the provider preempted the machine with this name recently.
	Preempted(ctx context.Context, name string) (bool, error)
}

// PreemptionLister is an optional Preemption method for the fast relaunch
// of a job whose spot machine the provider preempted before the job
// started (the lost VM check, internal/server/preemptfast.go).
// RecentPreemptions returns the machines that the provider preempted at
// or after since. A machine can be gone already (GCE: the termination
// action DELETE of a spot VM).
type PreemptionLister interface {
	RecentPreemptions(ctx context.Context, since time.Time) ([]PreemptedMachine, error)
}

// PreemptedMachine is one preemption of PreemptionLister.
type PreemptedMachine struct {
	Name string
	Zone string
	At   time.Time // the time of the preemption
	// ID is the provider ID of the machine (Instance.ID; GCE: the
	// target ID of the operation). "": not known.
	ID string
}

// DeleteLister is an optional Compute method: the recent deletes of
// machines that no delete path of the controller made (the janitor,
// internal/server/deletegone.go). GCE: the operations
// "delete" (an instance delete) of a principal that is not the controller
// and not the provider, and the operations
// "compute.instances.deferredDelete" (the delete at the max run time).
// A delete call of the controller is not in the list. RecentDeletes
// returns the deletes at or after since. It returns an error when it
// cannot tell the deletes of the controller apart (GCE: the account of
// the controller is not known).
type DeleteLister interface {
	RecentDeletes(ctx context.Context, since time.Time) ([]DeletedMachine, error)
}

// DeleteKind tells who deleted a machine of DeleteLister.
type DeleteKind string

const (
	// DeleteOther: a delete call of another principal (a person, a
	// script, another tool).
	DeleteOther DeleteKind = "other"
	// DeleteMaxRun: the provider deleted the machine at its max run time.
	DeleteMaxRun DeleteKind = "max_run"
)

// DeletedMachine is one delete of DeleteLister.
type DeletedMachine struct {
	Name string
	Zone string
	At   time.Time // the time of the delete operation
	// ID is the provider ID of the machine (Instance.ID; GCE: the
	// target ID of the operation). "": not known.
	ID   string
	Kind DeleteKind
}

// GuestFacts is an optional port: it reads the small facts that the agent
// writes on the machine (GCE guest attributes in the namespace "jobvm").
// The key of the result is "namespace/key". The start timeline and the
// failure class of a job use them (internal/jobend). Without it, these
// records have no guest part.
type GuestFacts interface {
	// GuestFacts returns the facts. A machine with no facts gives an
	// empty map and no error.
	GuestFacts(ctx context.Context, zone, name string) (map[string]string, error)
}

// SerialLog is an optional Compute method: the end of the serial port
// output of a machine (idea H3, internal/bootsig). The janitor reads it
// for a VM that did not register in time. The text can hold job output:
// the caller must never log it or write it to an event.
type SerialLog interface {
	// SerialTail returns at most max bytes of the end of the output of
	// serial port 1. A machine that does not exist, or that does not run,
	// gives "" and no error.
	SerialTail(ctx context.Context, zone, name string, max int) (string, error)
}

// StoppedSerial is an optional SerialLog method. SerialAfterStop tells if
// SerialTail can give the output of a machine that is powered off (for
// example STOPPED or TERMINATED). The janitor reads the serial output of
// a powered-off job VM for the FATAL line of the agent loader only when
// it is true. Without the method, the core uses false. GCE gives no
// output for a powered-off VM, so its value is false.
type StoppedSerial interface {
	SerialAfterStop() bool
}

// ErrImageNotFound tells that the boot image does not exist, or that the
// controller cannot use it. A retry does not help, except for an
// *ImageDeniedError that is new.
var ErrImageNotFound = errors.New("image not found or not usable")

// ImageDeniedError is an ErrImageNotFound: the provider refused the read
// of the image (GCE: HTTP 403). It can be a missing permission. It can
// also end soon: a new image was the head of its family some minutes
// before it was public. For tells for how long this process gets the
// refusal: the caller tries again while it is short.
type ImageDeniedError struct {
	Image string
	For   time.Duration
	Err   error
}

func (e *ImageDeniedError) Error() string {
	s := fmt.Sprintf("%v: %s: access denied", ErrImageNotFound, e.Image)
	if e.For >= time.Second {
		s += " for " + e.For.Round(time.Second).String()
	}
	return s + ": " + e.Err.Error()
}

func (e *ImageDeniedError) Unwrap() []error { return []error{ErrImageNotFound, e.Err} }

// ImageFacts are the facts of a boot image that the launcher needs.
type ImageFacts struct {
	Name   string // the image name (a family path gives its newest image)
	Arch   string // "x64", "arm64", or "" when the image does not tell
	DiskGB int    // the smallest boot disk for the image; 0 means unknown
	OS     string // "windows" for a Windows image, "linux" for another image, "" when not known
	// Older is set when the provider refused the newest image of the
	// family and these facts are of the last image that worked. It is the
	// path of that image: boot from it, not from the family path. Denied
	// is the text of the refusal.
	Older, Denied string
}

// ImageInfo is an optional port: it reads the facts of a boot image. The
// launcher uses it to make the boot disk large enough, and to stop a job
// whose arch does not match the image. An implementation caches the facts.
type ImageInfo interface {
	// Image returns the facts of the image or image family path. It
	// returns ErrImageNotFound (wrapped) when the image does not exist or
	// the controller has no right to use it.
	Image(ctx context.Context, path string) (ImageFacts, error)
}

// ImageRefresher is an optional method of an ImageInfo that caches the
// facts. The image warm-up uses it: it must see a new image of a family
// at once, not after the cache time.
type ImageRefresher interface {
	// ImageNow is Image with a new read. It also renews the cache.
	ImageNow(ctx context.Context, path string) (ImageFacts, error)
}

// ImageWarmer is an optional Compute method: the image warm-up
// (docs/start-time.md, "Image warm-up"). The first disk of a new image
// version in a zone is slow (GCE: 33 to 152 s for pd-balanced), because
// the cloud prepares the image for the zone and the disk type. A disk
// without a machine also does this preparation. Without this port, the
// core does no warm-up.
type ImageWarmer interface {
	// WarmImage makes one disk from the image in the zone, waits until
	// the disk is ready, and deletes it. It returns a *QuotaError on a
	// quota error, ErrNotOffered (wrapped) when the zone does not offer
	// the disk type, and ErrExists (wrapped) when a warm-up of the same
	// image, zone and disk type is in flight.
	WarmImage(ctx context.Context, w ImageWarm) error
	// WarmHelps tells if a warm-up disk of the disk type makes the next
	// machine insert fast. The core warms only these disk types.
	WarmHelps(diskType string) bool
	// PruneImageWarm deletes the warm-up disks of this install that are
	// older than age (leftovers of a stopped warm-up). It returns the
	// number of deleted disks.
	PruneImageWarm(ctx context.Context, age time.Duration) (int, error)
}

// ImageWarm is one warm-up: one image, zone and boot disk type.
type ImageWarm struct {
	// Image is the path of one image version, not of a family, for
	// example projects/P/global/images/NAME.
	Image    string
	SizeGB   int // the disk size: the image size (the smallest disk)
	Zone     string
	DiskType string // the boot disk type, for example pd-balanced
}

// PoolCompute is an optional port: the operations that warm pools
// (internal/pool) need. A provider without it has no warm pools.
type PoolCompute interface {
	// ListPool returns the machines with the label jobvm=pool.
	ListPool(ctx context.Context) ([]PoolVM, error)
	// SetLabels replaces the labels. It fails with ErrFingerprint when the
	// fingerprint is old (another caller changed the machine first).
	SetLabels(ctx context.Context, zone, name, fingerprint string, labels map[string]string) error
	// AddMetadata merges the items into the machine metadata.
	AddMetadata(ctx context.Context, zone, name string, items map[string]string) error
	// Ready tells if the agent on the machine reported jobvm/state=ready.
	Ready(ctx context.Context, zone, name string) (bool, error)
	Suspend(ctx context.Context, zone, name string) error
	Resume(ctx context.Context, zone, name string) error
	Stop(ctx context.Context, zone, name string) error
	Start(ctx context.Context, zone, name string) error
}

// PoolVM is a warm pool machine as the provider reports it.
type PoolVM struct {
	Name             string
	Zone             string
	Status           string // RUNNING, SUSPENDING, SUSPENDED, STOPPING, TERMINATED, ...
	Created          time.Time
	Labels           map[string]string
	LabelFingerprint string
	// MachineType is the machine type name or path (GCE: a URL). The
	// wake on delete takes the quota class from it. Empty: not known.
	MachineType string
}

// StickyStore is an optional port: it keeps the saved copies of sticky
// disks (GCP: disk images). See docs/sticky-disks.md.
type StickyStore interface {
	// LatestSticky returns the newest ready saved copy of the key. The
	// path is empty when the key has no saved copy.
	LatestSticky(ctx context.Context, key string) (StickySource, error)
	// SaveSticky stops the machine and starts the copy of its sticky disk
	// under save.Key. It does not wait for the copy. A second call for
	// the same disk starts no second copy. The caller decides if the job
	// can save (server/stickysave.go). It keeps the machine until
	// StickySaved is true, then deletes the machine and calls WarmSticky.
	SaveSticky(ctx context.Context, inst Instance, save StickySave) error
	// StickyThrottle tells if a new save of the key must wait. It reads
	// the state of the saved copies at the provider (not memory), so it
	// works across controller instances and retries. It returns
	// StickyOK, StickyThrottled (a save of the key is in flight, or the
	// newest copy is younger than p.Gap) or StickyCapped (p.MaxInFlight
	// saves of the install are in flight), and a reason for the log.
	// A copy of the same disk (a retry of the same save) is always OK.
	StickyThrottle(ctx context.Context, key, disk string, p StickyPolicy) (verdict, reason string, err error)
	// StickySaved tells if the copy of save.Disk is ready. It returns
	// ErrStickySaveFailed (wrapped) when the copy failed or does not
	// exist.
	StickySaved(ctx context.Context, save StickySave) (bool, error)
	// WarmSticky prepares the new copy of save.Key for fast restores in
	// save.Zones, marks it ready for restores, and deletes the old copies
	// of the key (it keeps StickyKeep copies). An error leaves the copy
	// usable but maybe slow to restore.
	WarmSticky(ctx context.Context, save StickySave) error
}

// StickyPolicy limits how often sticky disks save (docs/sticky-disks.md,
// "Save frequency" and "Repository size limit").
type StickyPolicy struct {
	// Gap is the shortest time between the starts of two saves of one
	// key. 0: no gap.
	Gap time.Duration
	// MaxInFlight is the largest number of saves of the install in flight
	// at one time (all keys). 0: no limit. Each key has at most 1.
	MaxInFlight int
	// Repo is the repository of the job ("owner/repo"). StickyThrottle
	// uses it when MaxRepoBytes > 0.
	Repo string
	// MaxRepoBytes is the stored size limit of all sticky copies of one
	// repository in bytes. 0: no limit.
	MaxRepoBytes int64
}

// StickyLimits configures the periodic cleanup of sticky disk copies
// (docs/sticky-disks.md). A zero field turns that rule off.
type StickyLimits struct {
	// UnusedAge deletes all copies of a sticky key when no job saved or
	// restored the key for longer than UnusedAge. 0: off.
	UnusedAge time.Duration
	// MaxRepoBytes deletes the oldest ready copies of a repository until
	// the stored bytes of the repository are at most MaxRepoBytes (and
	// deletes any ready copy larger than MaxRepoBytes). 0: off.
	MaxRepoBytes int64
}

// StickySweepResult counts the copies deleted by StickySweeper.SweepSticky.
type StickySweepResult struct {
	// UnusedImages is the number of copies deleted because their key was
	// unused for longer than StickyLimits.UnusedAge.
	UnusedImages int
	// UnusedKeys is the number of unused keys whose copies were deleted.
	UnusedKeys int
	// RepoSizeImages is the number of copies deleted to fit
	// StickyLimits.MaxRepoBytes.
	RepoSizeImages int
	// RepoSizeRepos is the number of repositories trimmed to
	// StickyLimits.MaxRepoBytes.
	RepoSizeRepos int
}

// StickySweeper is an optional port of StickyStore: the janitor calls
// SweepSticky to clean up unused sticky keys and to enforce the
// per-repository stored size limit.
type StickySweeper interface {
	SweepSticky(ctx context.Context, limits StickyLimits) (StickySweepResult, error)
}

// StickyRepoKey returns the 20-hex-character label value for a repository
// ("owner/repo", case-insensitive). Empty input returns "".
func StickyRepoKey(repo string) string {
	repo = strings.TrimSpace(strings.ToLower(repo))
	if repo == "" {
		return ""
	}
	h := sha256.Sum256([]byte(repo))
	return hex.EncodeToString(h[:10])
}

// Verdicts of StickyStore.StickyThrottle.
const (
	StickyOK        = "ok"
	StickyThrottled = "throttled"
	StickyCapped    = "cap"
)

// StickySource is a saved copy of a sticky disk.
type StickySource struct {
	Path   string // provider path; empty: no saved copy
	SizeGB int    // the disk size of the copy
	Kind   string // StickyFromImage or StickyFromSnapshot; empty when Path is empty
}

// Kinds of a sticky disk source. The launcher writes the kind to the VM
// metadata key jobvm-sticky-source. StickyFromEmpty is a new empty disk.
// StickyFromFallback is an empty disk after the provider refused the
// saved copy (for example a rate limit); such a disk does not save.
const (
	StickyFromImage    = "image"
	StickyFromSnapshot = "snapshot"
	StickyFromEmpty    = "empty"
	StickyFromFallback = "fallback"
)

// MetaStickySaving is the machine metadata key that a sticky save writes
// before it stops the machine: the Unix time of the start of the save.
// The janitor does not delete a powered-off machine with a recent mark.
const MetaStickySaving = "jobvm-sticky-saving"

// MetaPreemptNotice is the machine metadata with the preemption notice
// time of a spot machine in seconds (GCE: 120, or 0 for the GCE default
// of about 30 s). The controller writes it at the insert. A job cannot
// change it: the job VM has no permission to set the metadata.
const MetaPreemptNotice = "jobvm-preempt-notice-s"

// ErrStickySaveFailed tells that the copy of a sticky disk failed. A
// retry does not help; the key keeps its older copies.
var ErrStickySaveFailed = errors.New("sticky disk copy failed")

// ErrStickySource tells that the provider refused the source of the
// sticky disk: a rate limit, or the saved copy is gone. The launcher then
// creates the machine with an empty sticky disk. Compute.Insert returns it
// (wrapped).
var ErrStickySource = errors.New("sticky disk source refused")

// StickySave tells which lineage a sticky disk save writes to, and why.
// The values go to the snapshot labels for audit.
type StickySave struct {
	Key   string // the snapshot key (launcher.StickyKey or launcher.StickyRefKey)
	Repo  string // "owner/repo", for the repository label and size limit
	Ref   string // the ref scope of the lineage: StickyRefDefault or "refs/heads/BRANCH"
	Event string // the workflow run event of the job (push, schedule, ...)
	RunID int64  // the workflow run of the job
	// Disk is the name of the sticky disk that the save copies. WarmSticky
	// finds the new copy by it.
	Disk string
	// Zones are the zones that WarmSticky prepares the copy in: the
	// zones of the launch plan (Launcher.Cfg.Zones).
	Zones []string
	// MaxRepoBytes is the stored size limit of all sticky copies of Repo
	// in bytes (0: no limit). WarmSticky prunes the oldest copies of Repo
	// down to this limit after the warm-up.
	MaxRepoBytes int64
}

// StickyRefDefault is the ref scope of the default branch lineage.
const StickyRefDefault = "default"

// StickyKeep is the number of ready saved copies that JobVM keeps for
// each sticky key.
const StickyKeep = 2

// Region is one region that the controller can launch machines in.
type Region struct {
	Zones      []string `json:"zones"`      // zones to try, in order
	Subnetwork string   `json:"subnetwork"` // provider network path
	// TemplateX64 and TemplateArm64 are the instance templates of the
	// region (GCP: a regional template has the subnet of one region).
	// Empty: the provider builds the full machine request.
	TemplateX64   string `json:"template_x64,omitempty"`
	TemplateArm64 string `json:"template_arm64,omitempty"`
}
