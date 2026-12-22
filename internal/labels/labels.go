// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package labels parses the JobVM "runs-on" label into a VM specification.
//
// Syntax: "jobvm" followed by zero or more "/key=value" parts, for example
//
//	jobvm/cpu=8/ram=32/spot=true
//	jobvm/family=c4a/cpu=4/arch=arm64
//	jobvm/type=n2d-highmem-16/disk=200
//	jobvm/cpu=4+8/ram=16+/family=c3d+n2d+c4*
//	jobvm/extras=tmpfs+nested-virt/ssh=true
//	jobvm/image=full/cpu=4 (an image alias; see internal/image)
//	jobvm/os=windows/cpu=4 (Windows Server, x64 only; docs/windows.md)
//	jobvm/runtime=serverless/cpu=1 (a container, not a VM; docs/cloudrun.md)
//	jobvm/optimize=cost/max-start=60s/expected=15m (auto mode; docs/auto-mode.md)
//
// A job can also give the parts as separate labels:
//
//	runs-on: [jobvm, cpu=8, ram=32]
//
// RunsOn labels (runs-on=ID/...) work too; see runson.go. The install can
// also map a plain label (for example "dependabot") to parts; see plain.go.
package labels

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/image"
)

// Prefix is the label that marks a job for JobVM.
const Prefix = "jobvm"

// Spec is the VM specification that a job requests.
type Spec struct {
	CPU    int // vCPU count, or the low end of a range
	CPUMax int // high end of the vCPU range; 0: exactly CPU; -1: no upper limit
	// CPUAuto: cpu=auto. The controller picks the vCPU count from the
	// measured CPU use of the job (launcher/autocpu.go). CPU is the
	// fallback without history; CPUMax (when above 0) is a bound.
	CPUAuto bool
	RAMGB   int // memory in GB, or the low end of a range; 0 means 4 GB per vCPU
	RAMMax  int // high end of the memory range; 0: exactly RAMGB; -1: no upper limit
	// RAMAuto: ram=auto. The controller picks the memory from the
	// measured memory peaks and OOM kills of the job (launcher/autoram.go).
	// RAMGB and RAMMax are 0 until the launch sets them.
	RAMAuto     bool
	Family      string // machine families and patterns, "+" between them, for example "c3d+n2d+c4*"
	MachineType string // explicit machine type; overrides CPU, RAM and Family
	// SMTOff (smt=off, "full cores") asks for one thread per CPU core.
	// The job sees CPU vCPUs, and each vCPU is a full core. On a family
	// with 2 threads per core, the Sizer takes the type with 2 × CPU vCPUs
	// and turns off the second thread of each core; the cloud bills the
	// 2 × CPU vCPUs. On a family with 1 thread per core it changes
	// nothing. Opt-in only, never the default (smt.go).
	SMTOff bool
	Arch   string // "x64" or "arm64"
	// OS is the guest operating system: "" (Linux, the default) or
	// OSWindows. The key os= or a RunsOn Windows image id sets it.
	OS string
	// Runtime is "" (a VM, the default) or RuntimeServerless (a
	// container task, for example a Cloud Run job execution). The key
	// runtime= sets it. See docs/cloudrun.md.
	Runtime  string
	DiskGB   int    // boot disk size
	DiskSet  bool   // the labels have disk= (DiskGB is not the default)
	DiskType string // for example "pd-balanced"; empty means the family default
	// DiskClass is the class of the disk= key (Disk* constants): fast
	// (local SSD, else pd-ssd), ssd (pd-ssd) or standard (pd-balanced).
	// Empty: the install default (disk.go, docs/cost.md "Disk").
	DiskClass string
	Spot      bool // try spot capacity first
	Fallback  bool // fall back to on-demand when spot capacity is not available
	// SpotStrategy is the value of the spot= key as a strategy name
	// (Strategy* constants). Empty means: the job and the fleet set no
	// strategy; the install default applies. Spot and Fallback follow it.
	SpotStrategy string
	// Image is a VM image alias (internal/image) or a raw image path;
	// empty means the default. For runtime=serverless it is the name of
	// a serverless image of the install (ServerlessImage).
	Image       string
	Zone        string // pin one zone; empty means all configured zones
	MaxRunHours int    // hard limit for the VM life
	Isolation   string // "standard" or "strict"; empty means the install default

	// Runner capabilities (see README "Capabilities").
	SSH        bool   // open SSH through IAP for this VM (network tag jobvm-ssh)
	Extras     Extras // extras=a+b+c
	GPU        string // accelerator kind: l4, t4, a100, a100-80gb, h100; empty means none
	GPUCount   int    // number of GPUs; 0 when GPU is empty
	Sticky     string // sticky disk name; empty means none
	StickyGB   int    // sticky disk size in GB
	StickySave string // StickySaveAlways ("always"); empty means save on success only
	Retry      string // "when-interrupted" (re-run after a spot preemption) or "false"
	Region     string // region from the controller region list; empty means the default region
	Env        string // controller environment; empty means the default environment
	// DebugMinutes is the pause on failure (label key debug=,
	// docs/debug.md): after a failed job, the VM stays for this many
	// minutes for SSH. 0: no pause. The launcher applies it only when the
	// install allows SSH (enable_ssh_label), and caps it.
	DebugMinutes int
	// Private asks for a VM without an external IP that leaves the
	// network through the fixed egress IPs of the install (RunsOn
	// private=true). With egress = external_ip, the install needs
	// private_egress; else the job fails fast. See docs/egress.md.
	Private bool
	// Catalog references (jobvm/runner=<preset>, jobvm/fleet=<name>).
	// Parse only records them. internal/catalog applies them.
	Runner string
	Fleet  string
	// WorkerPool is the value of the worker-pool= key: a "+" list of
	// worker pool names ("p1+p2"), or of names with "!" ("!p1+!p2").
	// "cloud" names the cloud launcher. Empty: no rule. The key is not
	// pool=, because the RunsOn label pool= selects a fleet (runson.go).
	// internal/workerpool applies the rule (docs/worker-pools.md).
	WorkerPool string
	// Auto mode (optimize.go, docs/auto-mode.md). Optimize is a goal
	// (Optimize* constants), OptimizeOff, or "" (the install default).
	Optimize string
	MaxStart time.Duration // max-start=: a limit on the expected start time; 0: none
	MaxCost  float64       // max-cost=: a limit on the expected job cost in USD; 0: none
	Expected time.Duration // expected=: the expected job time; 0: from the history
}

// Extras are the optional VM features of the extras= key. The fields are
// plain booleans so that Spec stays comparable.
type Extras struct {
	Tmpfs       bool // job work dir, /tmp and Docker data on RAM
	LocalSSD    bool // job work dir and Docker data on local NVMe SSD
	NestedVirt  bool // nested virtualization (/dev/kvm)
	DockerCache bool // hook point for a Docker layer cache (not built yet)
	EBPF        bool // metadata jobvm-ebpf=true (eBPF job monitor); on by default, see EBPFOn
	// NoEBPF turns off the eBPF plugin for this job (extras=no-ebpf).
	NoEBPF bool
	// NoTelemetry turns off the VM telemetry and the eBPF plugin for this
	// job (extras=no-telemetry).
	NoTelemetry bool
	OTel        bool // metadata jobvm-otel=true (OpenTelemetry on the runner)
	// Build tool caches (docs/build-caches.md).
	NoBuildCache bool // no build tool caches for this job
	GoCache      bool // add the Go build cache (GOCACHEPROG) for this job
	CCache       bool // add the ccache remote storage and compiler wrappers for this job
	NoGitCache   bool // no checkout mirror for this job (docs/git-cache.md)
	// NoActionCache turns off the pre-baked action archive cache of the
	// image for this job (images/README.md, "Action archive cache").
	NoActionCache bool
	// The actions/cache wrappers of the agent (docs/cache.md,
	// "Throughput"). NoTarWrapper: no tar wrapper (and so no archive in
	// RAM) for this job. NoZstdWrapper: no zstdmt and unzstd wrappers.
	NoTarWrapper, NoZstdWrapper bool
	// ContainerTarWrapper: a tar wrapper for actions/cache in a job
	// container (R-CT-7, docs/cache.md "Container jobs"). Off by default.
	ContainerTarWrapper bool
	// Kernel tuning (images/README.md, "VM tuning").
	THPMadvise bool // transparent huge pages "madvise" (the Ubuntu default), not "always"
	// DockerNosync gives dockerd the nosync seccomp profile of the image:
	// fsync and the other sync calls return 0 in each container
	// (extras=docker-nosync, images/README.md "Docker nosync"). Opt-in only.
	DockerNosync bool
	// The JobVM cache (docs/cache.md).
	NoCache bool // no JobVM cache: no runner patch, no cache server, no build or git caches
	Cache   bool // use the JobVM cache when the install has cache_mode=opt-in
	// Unsafe I/O for package installs (D7, docs/ebpf.md "Unsafe I/O"):
	// dpkg force-unsafe-io and eatmydata for apt. UnsafeIO turns it on for
	// the job; NoUnsafeIO turns it off when the install default is on.
	UnsafeIO, NoUnsafeIO bool
	// OpenTelemetry eBPF Instrumentation (OBI, docs/obi.md): spans and RED
	// metrics of the HTTP, gRPC, SQL, Redis and Kafka calls of the job
	// services. OBI turns it on for the job; NoOBI turns it off when the
	// install default is on.
	OBI, NoOBI bool
	// NoSummary turns off the job summary at the job end for this job
	// (docs/job-summary.md).
	NoSummary bool
	// SummaryPrivate leaves the machine type and the cost out of the
	// GitHub job summary of this job (extras=summary-private, for a
	// public repository; docs/job-summary.md). The job log keeps them.
	SummaryPrivate bool
	// The job profile parts (docs/ebpf.md, "Job profile"). Bit i is
	// ProfileParts[i]. ProfileOff (extras=no-<part>) wins over ProfileOn
	// (extras=<part>).
	ProfileOn, ProfileOff uint16
	// The switches of the build records (D4, docs/ebpf.md "Build
	// records"). Bit i is BuildSwitches[i]. BuildOff
	// (extras=no-build-<tool>) wins over BuildOn (extras=build-<tool>).
	BuildOn, BuildOff uint8
}

// GPUKinds are the accepted values of the gpu= key.
var GPUKinds = []string{"l4", "t4", "a100", "a100-80gb", "h100"}

// Retry values.
const (
	RetryWhenInterrupted = "when-interrupted"
	RetryFalse           = "false"
)

// DefaultStickyGB is the sticky disk size when the label gives none.
const DefaultStickyGB = 50

// Values of the sticky-save= label key (docs/sticky-disks.md).
const (
	StickySaveSuccess = "success" // default: save after a successful job only (Spec.StickySave == "")
	StickySaveAlways  = "always"  // save after a failed job too
)

// Defaults returns the spec for a bare "jobvm" label.
func Defaults() Spec {
	return Spec{
		CPU:         2,
		Arch:        "x64",
		DiskGB:      75,
		Spot:        true,
		Fallback:    true,
		MaxRunHours: 6,
		Retry:       RetryWhenInterrupted,
	}
}

// ErrNotJobVM tells that the job does not ask for a JobVM runner.
var ErrNotJobVM = errors.New("labels: job does not request jobvm")

// Parse finds the JobVM label or labels in the job labels and returns the spec.
// It also takes RunsOn labels (runson.go) when they are on.
func Parse(jobLabels []string) (Spec, error) {
	parts, found, notes, err := collect(jobLabels)
	if !found {
		return Spec{}, ErrNotJobVM
	}
	logNotes(notes)
	if err != nil {
		return Spec{}, err
	}
	s := Defaults()
	arch := ""  // the arch= value, to compare with a RunsOn image id
	osKey := "" // the os= value, to compare with a RunsOn image id
	hasCPU := false
	for _, p := range parts {
		if p == "" {
			continue
		}
		k, v, ok := strings.Cut(p, "=")
		if !ok {
			return Spec{}, fmt.Errorf("labels: part %q has no '='", p)
		}
		k = strings.ToLower(strings.TrimSpace(k))
		if err := s.set(k, strings.TrimSpace(v)); err != nil {
			return Spec{}, err
		}
		switch k {
		case "arch":
			arch = s.Arch
		case "os":
			osKey = osName(s.OS)
		case "cpu":
			hasCPU = true
		}
	}
	if s.IsServerless() && !hasCPU {
		// The smallest unit is the default of a container job.
		s.CPU, s.CPUMax = ServerlessDefaultCPU, 0
	}
	if a := image.RunsOnArch(s.Image); a != "" && arch != "" && a != arch {
		return Spec{}, fmt.Errorf("labels: image %s is for arch %s, but the job asks for arch=%s", s.Image, a, arch)
	}
	if _, ok := image.RunsOn[s.Image]; ok && osKey != "" && osName(image.RunsOnOS(s.Image)) != osKey {
		return Spec{}, fmt.Errorf("labels: image %s is for os %s, but the job asks for os=%s", s.Image, osName(image.RunsOnOS(s.Image)), osKey)
	}
	return s, s.Validate()
}

// collect returns the "key=value" parts of the JobVM or RunsOn labels, in
// label order and in JobVM terms. found is false when no label asks for
// JobVM. notes tell about RunsOn keys that JobVM ignores or changes.
func collect(jobLabels []string) (parts []string, found bool, notes []Note, err error) {
	var native, runsOn, loose, flags, plain []string
	hasNative, hasRunsOn := false, false
	plainLabel := "" // the first mapped plain label (plain.go)
	for _, l := range jobLabels {
		l = strings.TrimSpace(l)
		lower := strings.ToLower(l)
		switch {
		case lower == Prefix:
			hasNative = true
		case strings.HasPrefix(lower, Prefix+"/"):
			hasNative = true
			native = append(native, strings.Split(l[len(Prefix)+1:], "/")...)
		case RunsOnEnabled() && isRunsOnHead(lower):
			hasRunsOn = true
			runsOn = append(runsOn, splitRunsOn(l)...)
		case strings.Contains(l, "="):
			// Separate "key=value" labels count only together with a "jobvm" or "runs-on=" label.
			loose = append(loose, l)
		case runsOnFlags[lower]:
			flags = append(flags, lower)
		default:
			if v, ok := plainParts(lower); ok {
				if plainLabel != "" && plainLabel != lower {
					err = fmt.Errorf("labels: the job has two plain labels %s and %s; use one of them", plainLabel, lower)
				}
				if plainLabel == "" {
					plainLabel = lower
					plain = strings.Split(v, "/")
				}
			}
		}
	}
	switch {
	case hasNative && hasRunsOn:
		return nil, true, nil, errors.New("labels: the job has a jobvm label and a runs-on label; use one of them")
	case hasNative:
		return append(native, loose...), true, nil, nil
	case hasRunsOn:
		parts, notes, err = translateRunsOn(append(append(runsOn, loose...), flags...))
		return parts, true, notes, err
	case plainLabel != "":
		// A jobvm or runs-on label wins over a plain label.
		if err != nil {
			return nil, true, nil, err
		}
		return append(plain, loose...), true, nil, nil
	}
	return nil, false, nil, nil
}

func (s *Spec) set(k, v string) error {
	var err error
	switch k {
	case "cpu":
		if strings.EqualFold(v, "auto") {
			s.CPUAuto = true
			if s.CPUMax == 0 {
				s.CPUMax = -1
			}
			return nil
		}
		s.CPUAuto = false
		s.CPU, s.CPUMax, err = parseRange(k, v, 1, 416)
	case "ram", "mem", "memory":
		if strings.EqualFold(v, "auto") {
			s.RAMAuto, s.RAMGB, s.RAMMax = true, 0, 0
			return nil
		}
		s.RAMAuto = false
		s.RAMGB, s.RAMMax, err = parseRange(k, v, 1, 12288)
		if err != nil && !strings.Contains(err.Error(), "is empty") {
			err = fmt.Errorf("%w, or auto (ram=auto)", err) // a bad number, not an empty range
		}
	case "family", "families":
		s.Family, err = parseFamilies(v)
	case "type", "machine", "machine-type":
		s.MachineType = strings.ToLower(v)
	case "arch":
		switch strings.ToLower(v) {
		case "x64", "amd64", "x86_64":
			s.Arch = "x64"
		case "arm64", "aarch64":
			s.Arch = "arm64"
		default:
			return fmt.Errorf("labels: unknown arch %q", v)
		}
	case "os":
		switch strings.ToLower(v) {
		case "linux", "ubuntu":
			s.OS = ""
		case "windows", "win":
			s.OS = OSWindows
		default:
			return fmt.Errorf("labels: os must be linux or windows, got %q", v)
		}
	case "runtime":
		switch strings.ToLower(v) {
		case "vm", "":
			s.Runtime = ""
		case RuntimeServerless, "cloudrun", "cloud-run":
			s.Runtime = RuntimeServerless
		default:
			return fmt.Errorf("labels: runtime must be vm or serverless, got %q", v)
		}
	case "disk":
		// A size in GB, or a disk class (disk.go). Two disk= parts give both.
		if _, aerr := strconv.Atoi(v); aerr == nil {
			s.DiskGB, err = posInt(k, v, 10, 65536)
			s.DiskSet = true
		} else {
			s.DiskClass, err = ParseDiskClass(v)
		}
	case "disk-type":
		s.DiskType = strings.ToLower(v)
	case "spot":
		var st string
		if st, err = ParseStrategy(v); err == nil {
			s.SetStrategy(st)
		}
	case "fallback":
		var fb bool
		if fb, err = parseBool(k, v); err == nil {
			s.setFallback(fb)
		}
	case "image":
		if v == "" {
			return errors.New("labels: image needs a value: an alias (for example image=full) or a path")
		}
		if !strings.Contains(v, "/") {
			v = strings.ToLower(v) // an alias
		}
		s.Image = v
		// A RunsOn image id names the arch too (image=ubuntu24-full-arm64),
		// and the OS (image=windows25-base-x64).
		if a := image.RunsOnArch(v); a != "" {
			s.Arch = a
			s.OS = image.RunsOnOS(v)
		}
	case "zone":
		s.Zone = strings.ToLower(v)
	case "isolation":
		switch strings.ToLower(v) {
		case "standard", "strict":
			s.Isolation = strings.ToLower(v)
		default:
			return fmt.Errorf("labels: isolation must be standard or strict, got %q", v)
		}
	case "max-hours":
		s.MaxRunHours, err = posInt(k, v, 1, 24)
	case "ssh":
		s.SSH, err = parseBool(k, v)
	case "smt":
		s.SMTOff, err = parseSMT(v)
	case "debug":
		s.DebugMinutes, err = parseDebug(v)
	case "extras":
		err = s.Extras.parse(v)
	case "tmpfs":
		s.Extras.Tmpfs, err = parseBool(k, v)
	case "local-ssd":
		s.Extras.LocalSSD, err = parseBool(k, v)
	case "nested-virt":
		s.Extras.NestedVirt, err = parseBool(k, v)
	case "gpu":
		s.GPU, s.GPUCount, err = parseGPU(v)
	case "sticky":
		s.Sticky, s.StickyGB, err = parseSticky(v)
	case "sticky-save":
		s.StickySave, err = parseStickySave(v)
	case "retry":
		switch strings.ToLower(v) {
		case RetryWhenInterrupted, "true", "yes", "on":
			s.Retry = RetryWhenInterrupted
		case "false", "no", "off", "never":
			s.Retry = RetryFalse
		default:
			return fmt.Errorf("labels: retry must be when-interrupted or false, got %q", v)
		}
	case "region":
		s.Region, err = parseName(k, v, 40)
	case "env":
		s.Env, err = parseName(k, v, 32)
	case "private":
		s.Private, err = parseBool(k, v)
	case "optimize":
		s.Optimize, err = ParseOptimize(v)
	case "max-start":
		s.MaxStart, err = parseDurationValue(k, v, MinMaxStart, MaxMaxStart)
	case "max-cost":
		s.MaxCost, err = parseCost(k, v)
	case "expected", "expected-time":
		s.Expected, err = parseDurationValue(k, v, MinExpected, MaxExpected)
	case "worker-pool", "worker-pools":
		s.WorkerPool, err = parseWorkerPool(v)
	case "runner", "fleet": // catalog references; see internal/catalog
		// A runner of a repository config can have "_" and "."
		// (RunsOn: runner=docker_with_ipv6); see internal/repoconfig.
		re := catalogName
		if k == "runner" {
			re = runnerRef
		}
		if !re.MatchString(strings.ToLower(v)) {
			return fmt.Errorf("labels: %s must match %s, got %q", k, re, v)
		}
		if k == "runner" {
			s.Runner = strings.ToLower(v)
		} else {
			s.Fleet = strings.ToLower(v)
		}
	default:
		return fmt.Errorf("labels: unknown key %q", k)
	}
	return err
}

// Validate checks the values that do not depend on the cloud catalog.
func (s Spec) Validate() error {
	if s.Extras.Tmpfs && s.Extras.LocalSSD {
		return errors.New("labels: extras tmpfs and local-ssd exclude each other")
	}
	if err := s.validateDisk(); err != nil {
		return err
	}
	if a := image.RunsOnArch(s.Image); a != "" && a != s.Arch {
		return fmt.Errorf("labels: image %s is for arch %s, but the job asks for arch=%s", s.Image, a, s.Arch)
	}
	if s.Region != "" && s.Zone != "" && !ZoneInRegion(s.Zone, s.Region) {
		return fmt.Errorf("labels: zone %s is not in region %s", s.Zone, s.Region)
	}
	if err := s.validateWindows(); err != nil {
		return err
	}
	if err := s.validateServerless(); err != nil {
		return err
	}
	if err := s.validateSMT(); err != nil {
		return err
	}
	if s.StickySave == StickySaveAlways && s.Sticky == "" && s.Runner == "" && s.Fleet == "" {
		return errors.New("labels: sticky-save=always needs sticky=NAME")
	}
	if s.MachineType != "" {
		if s.CPUAuto {
			return errors.New("labels: cpu=auto does not work with type=; use cpu=auto with family=")
		}
		if s.RAMAuto {
			return errors.New("labels: ram=auto does not work with type=; use ram=auto with cpu= and family=")
		}
		return nil
	}
	// Odd vCPU counts are a rule of the provider (the GCE Sizer), not of the labels.
	if s.CPUMax > 0 && s.CPUMax < s.CPU {
		return fmt.Errorf("labels: cpu range %d+%d is empty", s.CPU, s.CPUMax)
	}
	if s.RAMMax > 0 && s.RAMMax < s.RAMGB {
		return fmt.Errorf("labels: ram range %d+%d is empty", s.RAMGB, s.RAMMax)
	}
	return nil
}

// OSWindows is the Spec.OS value of a Windows job (label key os=windows).
const OSWindows = "windows"

// IsWindows tells if the job asks for a Windows VM.
func (s Spec) IsWindows() bool { return s.OS == OSWindows }

// osName returns the name of an OS value for a message: "" is linux.
func osName(os string) string {
	if os == "" {
		return "linux"
	}
	return os
}

// validateWindows refuses the keys that the Windows agent
// (startup-windows.ps1) does not support. Windows on GCE is x64 only.
func (s Spec) validateWindows() error {
	if !s.IsWindows() {
		return nil
	}
	if s.Arch == "arm64" {
		return errors.New("labels: os=windows needs arch=x64; Google Cloud has no Windows image for Arm (arm64)")
	}
	for _, x := range []struct {
		on   bool
		name string
	}{{s.Sticky != "", "sticky="}, {s.StickySave != "", "sticky-save="}, {s.Extras.Tmpfs, "extras=tmpfs"}, {s.Extras.LocalSSD, "extras=local-ssd"},
		{s.DiskClass == DiskFast, "disk=fast"},
		{s.Extras.EBPF, "extras=ebpf"}, {s.Extras.DockerCache, "extras=docker-cache"}, {s.GPU != "", "gpu="},
		{s.DebugMinutes > 0, "debug="}} {
		if x.on {
			return fmt.Errorf("labels: os=windows does not support %s yet (docs/windows.md)", x.name)
		}
	}
	return nil
}

// EBPFOn tells if the eBPF plugin runs for the job (docs/ebpf.md).
// installDefault is the Terraform setting ebpf_default (default true).
// extras=no-ebpf and extras=no-telemetry turn it off; extras=ebpf turns
// it on when the install default is off. It is always off for a
// Windows job and a serverless job: the plugin needs a Linux VM with
// root. (The labels refuse extras=ebpf for them.)
func (s Spec) EBPFOn(installDefault bool) bool {
	switch {
	case s.IsWindows() || s.IsServerless():
		return false
	case s.Extras.NoEBPF || s.Extras.NoTelemetry:
		return false
	}
	return s.Extras.EBPF || installDefault
}

// ProfileParts are the parts of the job profile of the eBPF plugin
// (docs/ebpf.md, "Job profile"; ebpf/internal/jobprof.Parts). Each part
// has the labels extras=<part> and extras=no-<part>, and a key of the
// Terraform variable ebpf_profiling ("-" as "_").
// The bits of Extras.ProfileOn and ProfileOff are uint16: at most 16
// parts.
var ProfileParts = []string{"cpu-profile", "offcpu", "exec-trace", "disk-io", "sched", "containers", "packages", "tests", "gpu", "flows", "inventory", "build", "cache-use", "udp", "tls-sni", "pmu"}

// ProfileOptIn are the job profile parts that are off by default (the
// Terraform default of ebpf_profiling, and the controller default without
// JOBVM_EBPF_PROFILING). extras=profiling does not turn them on; the
// label extras=<part> does. udp and tls-sni (R8 of
// a study) wait for a
// measurement on GCE (docs/ebpf.md "UDP and QUIC bytes", "TLS server
// names"); tls-sni also records host names. pmu (R10) changes the
// launch request of C4 and C4A VMs (the guest PMU) and waits for a test
// on GCE (docs/ebpf.md "CPU counters"). cache-use was in the list from
// 2026-11-27 to 2026-11-28.
var ProfileOptIn = []string{"udp", "tls-sni", "pmu"}

// profileBits returns the bits of all parts; without opt-in parts when
// optIn is false (extras=profiling).
func profileBits(optIn bool) uint16 {
	var b uint16
	for i, p := range ProfileParts {
		if optIn || !slices.Contains(ProfileOptIn, p) {
			b |= 1 << i
		}
	}
	return b
}

// BuildSwitches are the build tools with a switch of the build records
// (D4, docs/ebpf.md "Build records"; ebpf/internal/jobprof.BuildSwitches):
// the agent changes a setting of the tool so that it writes a record.
// Each one is off by default (Terraform build_records). The label
// extras=build-<tool> turns it on for one job; extras=no-build-<tool>
// turns it off.
var BuildSwitches = []string{"gradle", "bazel", "turbo", "go"}

// BuildRecords returns the build record switches of the job, in the
// order of BuildSwitches. installDefault is the Terraform setting
// build_records. A switch needs the build part of the job profile
// (parts): its record has no other reader.
func (s Spec) BuildRecords(installDefault []string, parts []string) []string {
	if !slices.Contains(parts, "build") {
		return nil
	}
	var out []string
	for i, t := range BuildSwitches {
		bit := uint8(1) << i
		if s.Extras.BuildOff&bit != 0 {
			continue
		}
		if slices.Contains(installDefault, t) || s.Extras.BuildOn&bit != 0 {
			out = append(out, t)
		}
	}
	return out
}

// BuildExtras returns the extras names of the build record labels of the
// job (for the metadata jobvm-extras).
func (e Extras) BuildExtras() []string {
	var out []string
	for i, t := range BuildSwitches {
		if e.BuildOn&(1<<i) != 0 {
			out = append(out, "build-"+t)
		}
		if e.BuildOff&(1<<i) != 0 {
			out = append(out, "no-build-"+t)
		}
	}
	return out
}

// ProfileParts returns the job profile parts that are on for the job, in
// the order of ProfileParts. ebpfDefault is the install default of the
// plugin (EBPFOn). installDefault holds the parts that are on by default
// (Terraform ebpf_profiling). Without the plugin, no part is on.
// extras=no-<part> turns a part off; extras=<part> turns it on.
func (s Spec) ProfileParts(ebpfDefault bool, installDefault map[string]bool) []string {
	if !s.EBPFOn(ebpfDefault) {
		return nil
	}
	var out []string
	for i, p := range ProfileParts {
		bit := uint16(1) << i
		if s.Extras.ProfileOff&bit != 0 {
			continue
		}
		if installDefault[p] || s.Extras.ProfileOn&bit != 0 {
			out = append(out, p)
		}
	}
	return out
}

// ProfileExtras returns the extras names of the profile labels of the
// job (for the metadata jobvm-extras).
func (e Extras) ProfileExtras() []string {
	var out []string
	for i, p := range ProfileParts {
		if e.ProfileOn&(1<<i) != 0 {
			out = append(out, p)
		}
		if e.ProfileOff&(1<<i) != 0 {
			out = append(out, "no-"+p)
		}
	}
	return out
}

// UnsafeIOOn tells if the job gets unsafe I/O for package installs (D7):
// extras=unsafe-io, or the install default (Terraform unsafe_io) without
// extras=no-unsafe-io. Only a Linux VM job: the agent of a Windows VM and
// a serverless task do not read it.
func (s Spec) UnsafeIOOn(installDefault bool) bool {
	if s.IsWindows() || s.IsServerless() || s.Extras.NoUnsafeIO {
		return false
	}
	return s.Extras.UnsafeIO || installDefault
}

// OBIOn tells if the job gets OpenTelemetry eBPF Instrumentation (OBI,
// docs/obi.md): extras=obi, or the install default (Terraform
// obi_default) without extras=no-obi. extras=no-telemetry turns it off
// too: OBI sends to the collector of the VM. Only a Linux VM job: the
// agent of a Windows VM and a serverless task do not read it.
func (s Spec) OBIOn(installDefault bool) bool {
	if s.IsWindows() || s.IsServerless() || s.Extras.NoOBI || s.Extras.NoTelemetry {
		return false
	}
	return s.Extras.OBI || installDefault
}

// OBIMinCPU is the smallest vCPU count without the OBI warning. On an
// e2-standard-2 (2 vCPU) OBI cut the requests per second of a test
// service by 23 %; on an n2-standard-4 by 2 % (docs/obi.md, "GCE test,
// 2026-11-28"). The agent logs a line and job.timeline gets
// details.obi_small_vm below this count; jobvm doctor warns when
// obi_default = true and the default job shape is below it. It is a
// warning only: OBI still runs.
const OBIMinCPU = 4

// RuntimeServerless is the Spec.Runtime value of a job in a container
// task instead of a VM (label key runtime=serverless; docs/cloudrun.md).
const RuntimeServerless = "serverless"

// ServerlessDefaultCPU is the vCPU count of a serverless job without cpu=.
const ServerlessDefaultCPU = 1

// ServerlessDefaultImage is the serverless image of a job without image=
// (Terraform serverless_images; docs/serverless.md).
const ServerlessDefaultImage = "base"

// ServerlessImageName is the form of a serverless image name: a lower
// case letter, then at most 11 lower case letters or digits. The name is
// part of the Cloud Run service name (49 characters at most), so it is
// short and has no "-".
var ServerlessImageName = regexp.MustCompile(`^[a-z][a-z0-9]{0,11}$`)

// ServerlessImage returns the serverless image name of the job: the
// image= value, or ServerlessDefaultImage.
func (s Spec) ServerlessImage() string {
	if s.Image == "" {
		return ServerlessDefaultImage
	}
	return s.Image
}

// IsServerless tells if the job asks for a container task, not a VM.
func (s Spec) IsServerless() bool { return s.Runtime == RuntimeServerless }

// validateServerless refuses the keys that need a VM. A serverless job
// runs in a container without root, without Docker and without a disk
// (docs/cloudrun.md). The provider checks the size (cpu=, ram=) and the
// arch against its shapes.
func (s Spec) validateServerless() error {
	if !s.IsServerless() {
		return nil
	}
	def := Defaults()
	for _, x := range []struct {
		on   bool
		name string
	}{
		{s.IsWindows(), "os=windows"},
		{s.MachineType != "", "type="},
		{s.Family != "", "family="},
		{s.Zone != "", "zone="},
		{s.DiskGB != def.DiskGB, "disk="},
		{s.DiskType != "", "disk-type="},
		{s.DiskClass != "", "disk=" + s.DiskClass},
		{s.GPU != "", "gpu="},
		{s.RAMAuto, "ram=auto"},
		{s.Sticky != "", "sticky="},
		{s.StickySave != "", "sticky-save="},
		{s.SSH, "ssh="},
		{s.DebugMinutes > 0, "debug="},
		{s.Private, "private="},
		{s.WorkerPool != "", "worker-pool="},
		{s.Extras.Tmpfs, "extras=tmpfs"},
		{s.Extras.LocalSSD, "extras=local-ssd"},
		{s.Extras.NestedVirt, "extras=nested-virt"},
		{s.SMTOff, "smt=off"},
		{s.Extras.DockerCache, "extras=docker-cache"},
		{s.Extras.DockerNosync, "extras=docker-nosync"},
		{s.Extras.EBPF, "extras=ebpf"},
		{s.Extras.OTel, "extras=otel"},
		{s.Extras.GoCache, "extras=go-cache"},
		{s.Extras.CCache, "extras=ccache"},
		{s.Isolation == "strict", "isolation=strict"},
		{s.SpotStrategy == StrategySpotOnly, "spot=spot-only"},
	} {
		if x.on {
			return fmt.Errorf("labels: runtime=serverless does not support %s; it needs a VM (docs/cloudrun.md)", x.name)
		}
	}
	// image= names a serverless image of the install (for example
	// image=node), not a VM image alias or path. The launcher checks
	// that the install has it.
	if s.Image != "" && !ServerlessImageName.MatchString(s.Image) {
		return fmt.Errorf("labels: runtime=serverless takes image=NAME, the name of a serverless image (for example image=node; docs/serverless.md), not %q", s.Image)
	}
	return nil
}

// RAM returns the requested memory in GB, with the default ratio of 4 GB per vCPU.
// For a range it returns the low end.
func (s Spec) RAM() int {
	if s.RAMGB > 0 {
		return s.RAMGB
	}
	return s.CPU * 4
}

// CPURange returns the accepted vCPU counts. hi is -1 for no upper limit.
func (s Spec) CPURange() (lo, hi int) {
	if s.CPUMax == 0 {
		return s.CPU, s.CPU
	}
	return s.CPU, s.CPUMax
}

// RAMRange returns the accepted memory in GB for a machine with cpu vCPUs.
// hi is -1 for no upper limit. Without a ram key, the machine needs 4 GB per vCPU.
func (s Spec) RAMRange(cpu int) (lo, hi int) {
	switch {
	case s.RAMGB == 0:
		return cpu * 4, cpu * 4
	case s.RAMMax == 0:
		return s.RAMGB, s.RAMGB
	}
	return s.RAMGB, s.RAMMax
}

// Families returns the family names and patterns of the family key, in order.
func (s Spec) Families() []string {
	if s.Family == "" {
		return nil
	}
	return strings.Split(s.Family, "+")
}

// The spot strategies of the spot= key (the design notes).
const (
	StrategySpotFirst     = "spot-first"     // spot in all candidates and zones, then on-demand
	StrategySpotOnly      = "spot-only"      // never on-demand; the job waits and retries
	StrategyOnDemand      = "on-demand"      // never spot
	StrategySpotShort     = "spot-short"     // spot when max-hours is 1 or less, else on-demand
	StrategyPriceCapacity = "price-capacity" // all options sorted by price plus a penalty
)

// Strategies are the accepted strategy names, the default first.
var Strategies = []string{StrategySpotFirst, StrategySpotOnly, StrategyOnDemand, StrategySpotShort, StrategyPriceCapacity}

// ParseStrategy reads a spot= value. The old values stay valid: true is
// spot-first and false is on-demand.
func ParseStrategy(v string) (string, error) {
	switch x := strings.ToLower(strings.TrimSpace(v)); x {
	case "true", "yes", "1", "on":
		return StrategySpotFirst, nil
	case "false", "no", "0", "off", "ondemand", "on_demand":
		return StrategyOnDemand, nil
	default:
		if slices.Contains(Strategies, x) {
			return x, nil
		}
	}
	return "", fmt.Errorf("labels: spot must be true, false or one of %v, got %q", Strategies, v)
}

// SetStrategy sets the spot strategy and the Spot and Fallback fields that follow from it.
func (s *Spec) SetStrategy(st string) {
	s.SpotStrategy = st
	s.Spot = st != StrategyOnDemand
	s.Fallback = st != StrategySpotOnly
}

// setFallback applies the old fallback= key: fallback=false makes spot-first spot-only.
func (s *Spec) setFallback(fb bool) {
	s.Fallback = fb
	switch {
	case !fb && (s.SpotStrategy == "" || s.SpotStrategy == StrategySpotFirst):
		s.SetStrategy(StrategySpotOnly)
	case fb && s.SpotStrategy == StrategySpotOnly:
		s.SetStrategy(StrategySpotFirst)
	}
}

// Strategy returns the spot strategy of the spec. A spec that sets no
// strategy gets def (the install default; empty means spot-first). A spec
// made in code with only Spot and Fallback gets the matching strategy.
func (s Spec) Strategy(def string) string {
	switch {
	case s.SpotStrategy != "":
		return s.SpotStrategy
	case !s.Spot:
		return StrategyOnDemand
	case !s.Fallback:
		return StrategySpotOnly
	case def != "":
		return def
	}
	return StrategySpotFirst
}

// RetryOnInterruption tells if the controller re-runs the job after a spot preemption.
func (s Spec) RetryOnInterruption() bool { return s.Retry != RetryFalse }

func (e *Extras) parse(v string) error {
	for _, x := range strings.Split(strings.ToLower(v), "+") {
		switch strings.TrimSpace(x) {
		case "":
		case "tmpfs":
			e.Tmpfs = true
		case "local-ssd", "localssd", "nvme":
			e.LocalSSD = true
		case "nested-virt", "nested-virtualization", "kvm":
			e.NestedVirt = true
		case "docker-cache":
			e.DockerCache = true
		case "ebpf":
			e.EBPF = true
		case "no-ebpf":
			e.NoEBPF = true
		case "no-telemetry":
			e.NoTelemetry = true
		case "otel":
			e.OTel = true
		case "no-build-cache":
			e.NoBuildCache = true
		case "go-cache":
			e.GoCache = true
		case "ccache":
			e.CCache = true
		case "no-git-cache":
			e.NoGitCache = true
		case "no-action-cache":
			e.NoActionCache = true
		case "no-tar-wrapper":
			e.NoTarWrapper = true
		case "no-zstd-wrapper":
			e.NoZstdWrapper = true
		case "container-tar-wrapper":
			e.ContainerTarWrapper = true
		case "thp-madvise":
			e.THPMadvise = true
		case "docker-nosync":
			e.DockerNosync = true
		case "no-cache":
			e.NoCache = true
		case "cache":
			e.Cache = true
		case "unsafe-io":
			e.UnsafeIO = true
		case "no-unsafe-io":
			e.NoUnsafeIO = true
		case "obi":
			e.OBI = true
		case "no-obi":
			e.NoOBI = true
		case "no-summary":
			e.NoSummary = true
		case "summary-private":
			e.SummaryPrivate = true
		case "profiling":
			e.ProfileOn = profileBits(false)
		case "no-profiling":
			e.ProfileOff = profileBits(true)
		default:
			name, off := strings.CutPrefix(x, "no-")
			if x == "gpu" {
				// extras=gpu does not attach a GPU. The GPU part is on by
				// default; extras=profiling turns it on with the others.
				return errors.New(`labels: extras=gpu is not known; use gpu=KIND (for example gpu=l4) for a GPU. The GPU metrics are on by default (extras=no-gpu turns them off)`)
			}
			if i := slices.Index(ProfileParts, name); i >= 0 {
				if off {
					e.ProfileOff |= 1 << i
				} else {
					e.ProfileOn |= 1 << i
				}
				continue
			}
			if t, ok := strings.CutPrefix(name, "build-"); ok {
				if i := slices.Index(BuildSwitches, t); i >= 0 {
					if off {
						e.BuildOff |= 1 << i
					} else {
						e.BuildOn |= 1 << i
					}
					continue
				}
			}
			return fmt.Errorf("labels: unknown extra %q (known: tmpfs, local-ssd, nested-virt, docker-cache, ebpf, no-ebpf, no-telemetry, otel, no-build-cache, go-cache, ccache, no-git-cache, no-action-cache, no-tar-wrapper, no-zstd-wrapper, container-tar-wrapper, thp-madvise, docker-nosync, cache, no-cache, unsafe-io, no-unsafe-io, obi, no-obi, no-summary, summary-private, profiling, no-profiling, %s, build-%s and their no- forms)", x, strings.Join(ProfileParts, ", "), strings.Join(BuildSwitches, ", build-"))
		}
	}
	return nil
}

// parseRange reads "N", "N+M" (N to M) or "N+" (N or more).
func parseRange(k, v string, lo, hi int) (int, int, error) {
	a, b, isRange := strings.Cut(v, "+")
	n, err := posInt(k, a, lo, hi)
	if err != nil || !isRange {
		return n, 0, err
	}
	if b == "" {
		return n, -1, nil
	}
	m, err := posInt(k, b, lo, hi)
	if err != nil {
		return 0, 0, err
	}
	if m < n {
		return 0, 0, fmt.Errorf("labels: %s range %q is empty", k, v)
	}
	if m == n {
		m = 0
	}
	return n, m, nil
}

var familyRe = regexp.MustCompile(`^[a-z][a-z0-9]*\*?$`)

// parseFamilies reads "c3d+n2d+c4*". A "*" at the end matches each family with that prefix.
func parseFamilies(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	var out []string
	for _, f := range strings.Split(v, "+") {
		f = strings.TrimSpace(f)
		if !familyRe.MatchString(f) {
			return "", fmt.Errorf("labels: bad family %q in %q", f, v)
		}
		if !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return strings.Join(out, "+"), nil
}

// parseGPU reads "l4" or "l4:2".
func parseGPU(v string) (string, int, error) {
	kind, count, hasCount := strings.Cut(strings.ToLower(strings.TrimSpace(v)), ":")
	kind = strings.TrimPrefix(kind, "nvidia-")
	switch kind {
	case "a100-40gb", "tesla-a100":
		kind = "a100"
	case "tesla-t4":
		kind = "t4"
	case "h100-80gb":
		kind = "h100"
	}
	if !slices.Contains(GPUKinds, kind) {
		return "", 0, fmt.Errorf("labels: gpu must be one of %v, with an optional :count, got %q", GPUKinds, v)
	}
	n := 1
	if hasCount {
		var err error
		if n, err = posInt("gpu count", count, 1, 16); err != nil {
			return "", 0, err
		}
	}
	return kind, n, nil
}

var nameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// parseSticky reads "NAME" or "NAME:GB".
func parseSticky(v string) (string, int, error) {
	name, size, hasSize := strings.Cut(strings.ToLower(strings.TrimSpace(v)), ":")
	if len(name) > 20 || !nameRe.MatchString(name) {
		return "", 0, fmt.Errorf("labels: sticky name must be 1 to 20 of [a-z0-9-], got %q", name)
	}
	gb := DefaultStickyGB
	if hasSize {
		var err error
		if gb, err = posInt("sticky size", strings.TrimSuffix(size, "gb"), 10, 2048); err != nil {
			return "", 0, err
		}
	}
	return name, gb, nil
}

// parseStickySave reads "success" (or "on-success") or "always". The
// default ("success") returns "", so Spec keeps its zero value.
func parseStickySave(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case StickySaveSuccess, "on-success":
		return "", nil
	case StickySaveAlways:
		return StickySaveAlways, nil
	}
	return "", fmt.Errorf("labels: sticky-save must be %s or %s, got %q", StickySaveSuccess, StickySaveAlways, v)
}

func parseName(k, v string, maxLen int) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if len(v) > maxLen || !nameRe.MatchString(v) {
		return "", fmt.Errorf("labels: %s must be 1 to %d of [a-z0-9-], got %q", k, maxLen, v)
	}
	return v, nil
}

func posInt(k, v string, lo, hi int) (int, error) {
	n, err := strconv.Atoi(v)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("labels: %s must be an integer from %d to %d, got %q", k, lo, hi, v)
	}
	return n, nil
}

// DefaultDebugMinutes is the pause of debug=true (docs/debug.md).
const DefaultDebugMinutes = 15

// MaxDebugMinutes is the hard limit of a pause, also after extends. The
// install limit (Terraform debug_max_minutes) can only be lower.
const MaxDebugMinutes = 60

// parseDebug reads the value of debug=: true (DefaultDebugMinutes),
// false, or minutes from 1 to MaxDebugMinutes ("30" or "30m"). "0" is
// false and "1" is one minute.
func parseDebug(v string) (int, error) {
	lv := strings.ToLower(strings.TrimSpace(v))
	switch lv {
	case "true", "yes", "on":
		return DefaultDebugMinutes, nil
	case "false", "no", "off", "0":
		return 0, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(lv, "m"))
	if err != nil || n < 1 || n > MaxDebugMinutes {
		return 0, fmt.Errorf("labels: debug must be true, false or minutes from 1 to %d, got %q", MaxDebugMinutes, v)
	}
	return n, nil
}

func parseBool(k, v string) (bool, error) {
	switch strings.ToLower(v) {
	case "true", "yes", "1", "on":
		return true, nil
	case "false", "no", "0", "off":
		return false, nil
	}
	return false, fmt.Errorf("labels: %s must be true or false, got %q", k, v)
}

// IsJobVM tells if the labels request a JobVM runner: a "jobvm" label, a
// RunsOn label when RunsOn labels are on, or a plain label of the install
// map (plain.go).
func IsJobVM(jobLabels []string) bool {
	return slices.ContainsFunc(jobLabels, func(l string) bool {
		l = strings.ToLower(strings.TrimSpace(l))
		if _, plain := plainParts(l); plain {
			return true
		}
		return l == Prefix || strings.HasPrefix(l, Prefix+"/") || (RunsOnEnabled() && isRunsOnHead(l))
	})
}

// EnvOf returns the env= value of the job labels, or "" when the job has
// none. Other parts of the label can be wrong: the install of that env then
// takes the job and tells the label error.
func EnvOf(jobLabels []string) string {
	parts, _, _, err := collect(jobLabels)
	if err != nil {
		// collect gives no parts, for example for a RunsOn label with a bad
		// part. Read the env= of each label.
		parts = nil
		for _, l := range jobLabels {
			parts = append(parts, strings.Split(l, "/")...)
		}
	}
	env := ""
	for _, p := range parts {
		k, v, _ := strings.Cut(p, "=")
		if strings.ToLower(strings.TrimSpace(k)) != "env" {
			continue
		}
		if e, err := parseName("env", v, 32); err == nil {
			env = e // the last one wins, as in Parse
		}
	}
	return env
}

// NearMiss returns the first label that has the text "jobvm" when the job
// has no JobVM label, for example "jobvm-cpu=2". Else it returns "".
func NearMiss(jobLabels []string) string {
	if IsJobVM(jobLabels) {
		return ""
	}
	for _, l := range jobLabels {
		if strings.Contains(strings.ToLower(l), Prefix) {
			return l
		}
	}
	return ""
}

// --- Catalog support (internal/catalog). Keep this block together. ---

// catalogName is the syntax of preset and fleet names.
var catalogName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// runnerRef is the syntax of the runner= value: a preset name, or a runner
// name of a repository config (internal/repoconfig).
var runnerRef = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// parseWorkerPool checks a worker-pool= value: "a+b" or "!a+!b". All
// names have "!", or none has it.
func parseWorkerPool(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "" {
		return "", errors.New("labels: worker-pool needs a value: a pool name, NAME+NAME, or !NAME")
	}
	parts := strings.Split(v, "+")
	neg := strings.HasPrefix(parts[0], "!")
	for _, p := range parts {
		if strings.HasPrefix(p, "!") != neg {
			return "", fmt.Errorf("labels: worker-pool %q mixes NAME and !NAME; use one form", v)
		}
		if !catalogName.MatchString(strings.TrimPrefix(p, "!")) {
			return "", fmt.Errorf("labels: worker-pool name must match %s, got %q", catalogName, p)
		}
	}
	return v, nil
}

// ValidName tells if s is a valid preset or fleet name.
func ValidName(s string) bool { return catalogName.MatchString(s) }

// Set applies one "key=value" part to the spec. The catalog uses it to
// apply preset parts and job overrides on top of a base spec.
func (s *Spec) Set(key, value string) error {
	return s.set(strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value))
}

// Parts returns the "key=value" parts of the JobVM labels, in label order.
// It uses the same rules as Parse, also for RunsOn labels (the parts are in
// JobVM terms). The keys are lower case. Labels with an error give no parts.
func Parts(jobLabels []string) [][2]string {
	parts, _, _, err := collect(jobLabels)
	if err != nil {
		return nil
	}
	var out [][2]string
	for _, p := range parts {
		if k, v, ok := strings.Cut(p, "="); ok {
			out = append(out, [2]string{strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)})
		}
	}
	return out
}
