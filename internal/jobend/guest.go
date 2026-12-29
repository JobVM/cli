// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// The guest attributes that the agent writes (startup.sh, block "jobvm
// guest facts"). The namespace is "jobvm". Each value is a short list of
// "key=value" pairs with integer values, separated by spaces.
const (
	// AttrTimeline holds Unix milliseconds: kernel, agent, runner (the
	// runner start), registered, job_start and job_end (the runner log).
	// watch=1: the agent writes job_start when the job starts.
	// clock_offset_us and clock_sync are the chrony state at the job
	// start (Guest.ClockOffsetUS). jobvm_cpu_ms, jobvm_mem_mb and
	// jobvm_units are the overhead of the JobVM units (Guest.Overhead).
	// tar_wrapper, zstdmt_wrapper and unzstd_wrapper are the state of the
	// actions/cache wrappers (Guest.CacheWrappers).
	AttrTimeline = "jobvm/timeline"
	// AttrFacts holds the signals for the failure class: oom, oom_full
	// (the OOM kills on a full VM, from the kernel log), enospc,
	// disk_free_mb, disk_used_pct, net, ghfail, preempt, rc, deprecated
	// (GitHub refused the runner version) and done.
	AttrFacts = "jobvm/facts"
	// AttrUsage holds the resource use of the job (docs/rightsizing.md):
	// cpu_p50, cpu_p95 and cpu_max (permille of all vCPUs, from 5 s
	// samples of /proc/stat), mem_p95_mb and mem_max_mb (MemTotal minus
	// MemAvailable), mem_total_mb, vcpus, n (the sample count) and
	// interval_s. Only the samples between the job start and the job
	// end count, when the agent knows these times. A newer agent adds
	// the CPU shares (permille): cpu_avg (busy, steal in it), iowait_avg,
	// iowait_p95, steal_avg, steal_p95 and idle_avg, and the swap
	// totals swap_in_mb and swap_out_mb (pswpin and pswpout).
	AttrUsage = "jobvm/usage"
	// AttrCPU is the CPU model that the guest sees (the first "model
	// name" line of /proc/cpuinfo), as plain text. It is the only value
	// that is not a list of pairs. D2 of
	// a study.
	AttrCPU = "jobvm/cpu"
	// AttrPreempt: the agent got the spot preemption notice
	// (docs/spot-notice.md). notice is the Unix ms of the notice, and
	// window_s is the notice time of the VM (metadata
	// jobvm-preempt-notice-s: 120 or 0).
	AttrPreempt = "jobvm/preempt"
	// AttrBundlePrefix starts the result of the bundle hash check of one
	// bundle (startup.sh bundle_verify; docs/security.md, "Bundle hash
	// check"): jobvm/bundle-cache and jobvm/bundle-otelcol. The value is
	// BundleOK, BundleMismatch or BundleNoHash.
	AttrBundlePrefix = "jobvm/bundle-"
	// AttrFetchPrefix starts the boot probe of one bundle download
	// (startup.sh bundle_get and startup-windows.ps1 Get-Bundle;
	// a study):
	// jobvm/fetch-cache and jobvm/fetch-otelcol. The agent writes it only
	// when the download needed more than one try, or failed with a
	// transient error: tries, seconds, curl_exit, http (0: no HTTP
	// answer) and connect (the answer of the HTTP proxy to CONNECT; 0: no
	// proxy, no answer or an older agent). Guest.Fetches.
	AttrFetchPrefix = "jobvm/fetch-"
	// AttrGitLab is the GitLab job that the runner of a GitLab VM took
	// (startup.sh, block "jobvm gitlab runner"): job (the job ID) and
	// project (the project ID; 0 or no key: not known). A job on the VM
	// can write a false value: the controller checks the job with the
	// GitLab API before it uses it.
	AttrGitLab = "jobvm/gitlab"
	// AttrGitLabAlive is the heartbeat of the gitlab-runner process of a
	// GitLab VM: t (Unix milliseconds of the VM clock). The agent writes
	// it at the runner start and each minute while the runner runs. The
	// janitor keeps a VM with a fresh heartbeat when the job fact is not
	// there (review 2026-11-28 afternoon, finding 7).
	AttrGitLabAlive = "jobvm/gitlab-alive"
)

// The results of the bundle hash check.
const (
	BundleOK       = "ok"       // the SHA-256 matched the release manifest
	BundleMismatch = "mismatch" // the agent refused the bundle
	BundleNoHash   = "nohash"   // no release hash: refused with enforce, used with warn
)

// BundleKinds are the bundles of the check (AttrBundlePrefix + kind).
var BundleKinds = []string{"cache", "otelcol"}

// CacheWrapperKeys are the timeline keys of the actions/cache wrappers
// of the agent (startup.sh cache_wrap_state; R-CT-3). They are also the
// job.timeline details keys.
var CacheWrapperKeys = []string{"tar_wrapper", "zstdmt_wrapper", "unzstd_wrapper"}

// The states of a cache wrapper (Guest.CacheWrappers).
const (
	WrapperOn   = "on"   // the wrapper of the agent was in place
	WrapperOff  = "off"  // a label turned it off (extras=no-tar-wrapper, extras=no-zstd-wrapper)
	WrapperNone = "none" // not in place for a different reason (no tool, no python3, a file of the image)
)

// MaxCPUModel limits the length of the CPU model text.
const MaxCPUModel = 96

// MaxClockOffsetUS is the largest clock offset that the parser accepts
// (one day). A larger value is a bad value, not a clock.
const MaxClockOffsetUS = 86_400_000_000

// MaxNoticeWindowS is the largest notice time that the parser accepts.
// GCE allows 0 and 120 s.
const MaxNoticeWindowS = 600

// Usage is the resource use of the job on the VM. Samples 0: not known.
type Usage struct {
	CPUP50, CPUP95, CPUMax int64 // permille of all vCPUs (0 to 1000)
	MemP95MB, MemMaxMB     int64 // used memory in MiB
	MemTotalMB             int64 // the memory of the VM in MiB
	VCPUs                  int64
	Samples                int64
	IntervalS              int64
	// Shares is true when the agent sent the CPU shares and the swap
	// totals (a newer agent). The shares are permille of all vCPUs: the
	// busy mean (steal in it), iowait (mean and p95), steal (mean and
	// p95) and idle (without iowait). Busy, iowait and idle add up to
	// about 1000.
	Shares                       bool
	CPUAvg, IOWaitAvg, IOWaitP95 int64
	StealAvg, StealP95, IdleAvg  int64
	// SwapInMB and SwapOutMB are the swap traffic of the VM in the job
	// time (pswpin and pswpout of /proc/vmstat), in MiB.
	SwapInMB, SwapOutMB int64
}

// Guest is what the agent reported. A zero value is not known.
type Guest struct {
	Kernel, Agent, RunnerStart, Registered, JobStart, JobEnd time.Time

	// OOMKills is the oom_kill count of the kernel (/proc/vmstat) since the
	// runner start (an older agent: since the boot).
	OOMKills int64
	// OOMFull is the part of OOMKills that the kernel log shows as a kill on
	// a full VM (the fact oom_full). OOMLog is false when it is not known: an
	// older agent, or a log that is not readable or not complete.
	OOMFull int64
	OOMLog  bool
	// ENOSPC is the count of "No space left on device" lines in the
	// runner logs.
	ENOSPC int64
	// DiskFreeMB is the smallest free space of the job file systems at
	// the end, in MiB. -1: not known.
	DiskFreeMB int64
	// DiskUsedPct is the largest use of the job file systems, in percent.
	DiskUsedPct int64
	// NetErrors is the count of network errors in the worker log of the
	// runner (the worker talks only to GitHub).
	NetErrors int64
	// GitHubConnFails is the count of failed TCP connections to GitHub
	// hosts in the eBPF summary.
	GitHubConnFails int64
	// Preempt: the agent got the spot preemption notice.
	Preempt bool
	// RunnerRC is the exit code of the runner. -1: not known.
	RunnerRC int64
	// Done: the agent wrote the facts after the runner ended.
	Done bool
	// NoJob: the job flag of the last facts is job=0 (job=1: the agent
	// found a job start or a job end in the runner log). The agent
	// writes the flag with done=1 in one write, so a lost timeline write
	// does not hide a job. false: job=1, or not known (an older agent).
	NoJob bool
	// RunnerDeprecated: GitHub refused the runner version (the runner
	// exit code 7, or the log line "is deprecated and cannot receive
	// messages"). The image needs a newer runner.
	RunnerDeprecated bool
	// RunnerVersion is the version of actions/runner that ran the job, from
	// the log of the runner (timeline key runner_version). "": not known (an
	// older agent, a GitLab job).
	RunnerVersion string
	// RunnerCrashed: the GitHub runner program started a job and stopped
	// before the job ended, with no stop by JobVM or the cloud (the fact
	// runner_crash). RunnerCrashCode is its exit code (139: signal 11), or
	// 0 when it is not known. An older agent does not send the fact.
	RunnerCrashed   bool
	RunnerCrashCode int64
	// JobWatch: the agent writes job_start to the timeline when the job
	// starts, not only at the end (timeline key watch=1). Only then does
	// a missing JobStart tell that the job did not start (the hung runner
	// watchdog, server/lifecycle.go).
	JobWatch bool
	// ClockKnown: the agent read the chrony state (timeline keys
	// clock_offset_us and clock_sync). ClockOffsetUS is the offset of the
	// guest clock from the NTP time in microseconds: above 0 the guest
	// clock is fast, below 0 it is slow (chronyc tracking, "System
	// time"). ClockSync is 1 when chrony is synchronised, 0 when not,
	// and -1 when not known (observability gap review 4.1).
	ClockKnown    bool
	ClockOffsetUS int64
	ClockSync     int64
	// Overhead is the CPU and memory of the JobVM units (timeline keys
	// jobvm_cpu_ms, jobvm_mem_mb and jobvm_units; R-DI-2).
	Overhead Overhead
	// CacheWrappers is the state of each actions/cache wrapper
	// (CacheWrapperKeys): WrapperOn, WrapperOff or WrapperNone. A key
	// that the agent did not write is not in the map. nil: no key (no
	// JobVM cache, or an older agent).
	CacheWrappers map[string]string
	// Usage is the CPU and memory use of the job (AttrUsage).
	Usage Usage
	// GitLabJob and GitLabProject are the GitLab job of the VM
	// (AttrGitLab). 0: not known.
	GitLabJob, GitLabProject int64
	// GitLabAlive is the last heartbeat of the gitlab-runner process
	// (AttrGitLabAlive); zero: none.
	GitLabAlive time.Time
	// Health is the pressure and network report of the eBPF plugin
	// (AttrHealth, health.go); nil without the plugin. The host groups
	// are not checked yet: the caller calls CheckGroups.
	Health *Health
	// CPUModel is the CPU model that the guest sees (AttrCPU); empty: not
	// known.
	CPUModel string
	// NoticeAt is the time of the spot preemption notice (AttrPreempt);
	// zero: no notice. NoticeWindowS is the notice time of the VM in
	// seconds (0: the GCE default, about 30 s to the stop).
	NoticeAt      time.Time
	NoticeWindowS int64
	// Profile is the job profile of the eBPF plugin (AttrProfile,
	// profile.go); nil without the plugin or without a profile part.
	Profile *Profile
	// Err is the error signature of the job (AttrErrSig, errsig.go);
	// zero without an error line.
	Err ErrSig
	// StepNames maps GitHub step IDs (for example __run_2) to display
	// names from the runner worker log (AttrStepNames, stepnames.go);
	// nil when absent or invalid.
	StepNames map[string]string
	// Security is the security notable events of the eBPF plugin
	// (AttrSecurity, security.go); nil without an event, or when the
	// destination logging is off.
	Security *Security
	// Bundles is the result of the bundle hash check for each bundle kind
	// (AttrBundlePrefix). A kind that the agent did not check is not in it.
	Bundles map[string]string
	// Fetches is the boot probe of the bundle downloads for each bundle
	// kind (AttrFetchPrefix). nil: all downloads worked at the first try,
	// or an older agent.
	Fetches map[string]Fetch
}

// Fetch is the boot probe of one bundle download (AttrFetchPrefix).
type Fetch struct {
	Tries    int64 // the download tries of all downloads of the bundle in this boot (1 to MaxFetchTries)
	Seconds  int64 // the time of all tries
	CurlExit int64 // the curl exit code of the last try; 0: the download worked
	HTTP     int64 // the HTTP status of the last try; 0: no HTTP answer
	Connect  int64 // the answer of the HTTP proxy to CONNECT at the last try; 0: no proxy or no answer
}

// MaxFetchTries and MaxFetchSeconds limit the values of a Fetch. A larger
// value is a bad value: a guest is not trusted.
const (
	MaxFetchTries   = 100
	MaxFetchSeconds = 3600
)

// parseFetch checks the values of a boot probe. ok is false for a bad
// value.
func parseFetch(v string) (Fetch, bool) {
	p := pairs(v)
	f := Fetch{Tries: p["tries"], Seconds: p["seconds"], CurlExit: p["curl_exit"], HTTP: p["http"], Connect: p["connect"]}
	if f.Tries < 1 || f.Tries > MaxFetchTries || f.Seconds < 0 || f.Seconds > MaxFetchSeconds ||
		f.CurlExit < 0 || f.CurlExit > 255 || f.HTTP < 0 || f.HTTP > 999 || f.Connect < 0 || f.Connect > 999 {
		return Fetch{}, false
	}
	return f, true
}

// maxFact limits a count from the guest: a guest is not trusted, and a
// value only selects a class.
const maxFact = 1_000_000

func pairs(v string) map[string]int64 {
	out := map[string]int64{}
	for i, f := range strings.Fields(v) {
		if i >= 32 {
			break
		}
		k, s, ok := strings.Cut(f, "=")
		if !ok || len(k) > 32 {
			continue
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			continue
		}
		out[k] = n
	}
	return out
}

// runnerVersionRE is a version of actions/runner. The job can write the log of
// the runner, so any other text is not a version.
var runnerVersionRE = regexp.MustCompile(`^[0-9]{1,4}(\.[0-9]{1,6}){1,3}$`)

// runnerVersion is the value of the key runner_version of a timeline fact. It
// is not a number, so pairs does not have it.
func runnerVersion(timeline string) string {
	for f := range strings.FieldsSeq(timeline) {
		if v, ok := strings.CutPrefix(f, "runner_version="); ok && runnerVersionRE.MatchString(v) {
			return v
		}
	}
	return ""
}

// ms returns the time of a Unix millisecond value. A value outside
// 2020 to 2100 gives zero (a broken clock or a bad value).
func ms(v int64) time.Time {
	const lo, hi = 1577836800000, 4102444800000
	if v < lo || v > hi {
		return time.Time{}
	}
	return time.UnixMilli(v).UTC()
}

func clampFact(v int64) int64 { return max(0, min(v, maxFact)) }

// Overhead is the CPU and the memory of the JobVM units on the VM (the
// eBPF plugin, the profiler, the collector, the cache server, OBI and the
// proxies; not the agent): facts_overhead in startup.sh. The agent reads
// it after the runner exit.
type Overhead struct {
	Known bool
	CPUMS int64 // the sum of the CPU time of the units since their start
	MemMB int64 // the sum of the memory peaks of the units (an upper bound)
	Units int64 // the count of the units that ran
}

// maxOverhead is the bound of an overhead value (about 31 years of CPU
// time in milliseconds, 1 EiB of memory in MiB).
const maxOverhead = 1 << 40

// ParseGuest reads the guest attributes (key: "namespace/key", value).
// Unknown keys and bad values are ignored.
func ParseGuest(attrs map[string]string) Guest {
	g := Guest{DiskFreeMB: -1, RunnerRC: -1, ClockSync: -1}
	if v, ok := attrs[AttrTimeline]; ok {
		p := pairs(v)
		g.Kernel, g.Agent, g.RunnerStart = ms(p["kernel"]), ms(p["agent"]), ms(p["runner"])
		g.Registered, g.JobStart, g.JobEnd = ms(p["registered"]), ms(p["job_start"]), ms(p["job_end"])
		g.JobWatch = p["watch"] == 1
		g.RunnerVersion = runnerVersion(v)
		if off, ok := p["clock_offset_us"]; ok && off >= -MaxClockOffsetUS && off <= MaxClockOffsetUS {
			g.ClockKnown, g.ClockOffsetUS = true, off
			if v, ok := p["clock_sync"]; ok && (v == 0 || v == 1) {
				g.ClockSync = v
			}
		}
		if n, ok := p["jobvm_units"]; ok && n > 0 && n <= 64 {
			c, m := p["jobvm_cpu_ms"], p["jobvm_mem_mb"]
			if c >= 0 && c <= maxOverhead && m >= 0 && m <= maxOverhead {
				g.Overhead = Overhead{Known: true, CPUMS: c, MemMB: m, Units: n}
			}
		}
		for _, k := range CacheWrapperKeys {
			v, ok := p[k]
			if !ok || v < 0 || v > 2 {
				continue
			}
			if g.CacheWrappers == nil {
				g.CacheWrappers = map[string]string{}
			}
			g.CacheWrappers[k] = [...]string{WrapperOff, WrapperOn, WrapperNone}[v]
		}
	}
	if v, ok := attrs[AttrFacts]; ok {
		p := pairs(v)
		g.OOMKills, g.ENOSPC = clampFact(p["oom"]), clampFact(p["enospc"])
		if full, ok := p["oom_full"]; ok && full >= 0 {
			g.OOMLog, g.OOMFull = true, clampFact(full)
		}
		g.NetErrors, g.GitHubConnFails = clampFact(p["net"]), clampFact(p["ghfail"])
		if n, ok := p["disk_free_mb"]; ok && n >= 0 {
			g.DiskFreeMB = min(n, 1<<40)
		}
		g.DiskUsedPct = max(0, min(p["disk_used_pct"], 100))
		if n, ok := p["rc"]; ok && n >= 0 && n < 256 {
			g.RunnerRC = n
		}
		g.Preempt = p["preempt"] == 1
		g.Done = p["done"] == 1
		if j, ok := p["job"]; ok && j == 0 {
			g.NoJob = true
		}
		g.RunnerDeprecated = p["deprecated"] == 1
		if n, ok := p["runner_crash"]; ok && n >= 0 && n < 256 {
			g.RunnerCrashed, g.RunnerCrashCode = true, n
		}
	}
	if v, ok := attrs[AttrUsage]; ok {
		g.Usage = parseUsage(pairs(v))
	}
	if v, ok := attrs[AttrGitLab]; ok {
		p := pairs(v)
		if j := p["job"]; j > 0 {
			g.GitLabJob = j
			g.GitLabProject = max(p["project"], 0)
		}
	}
	if v, ok := attrs[AttrGitLabAlive]; ok {
		g.GitLabAlive = ms(pairs(v)["t"])
	}
	g.CPUModel = cleanText(attrs[AttrCPU], MaxCPUModel)
	if v, ok := attrs[AttrPreempt]; ok {
		p := pairs(v)
		g.NoticeAt = ms(p["notice"])
		if w := p["window_s"]; w > 0 && w <= MaxNoticeWindowS {
			g.NoticeWindowS = w
		}
		if !g.NoticeAt.IsZero() {
			g.Preempt = true
		}
	}
	if h, ok := ParseHealth(attrs[AttrHealth], func(string) bool { return true }); ok {
		g.Health = &h
	}
	if p, ok := ParseProfile(attrs[AttrProfile]); ok {
		g.Profile = &p
	}
	g.Err = ParseErrSig(attrs[AttrErrSig])
	g.StepNames = ParseStepNames(attrs[AttrStepNames])
	if sec, ok := ParseSecurity(attrs[AttrSecurity]); ok {
		g.Security = &sec
	}
	for _, k := range BundleKinds {
		switch v := strings.TrimSpace(attrs[AttrBundlePrefix+k]); v {
		case BundleOK, BundleMismatch, BundleNoHash:
			if g.Bundles == nil {
				g.Bundles = map[string]string{}
			}
			g.Bundles[k] = v
		}
		if f, ok := parseFetch(attrs[AttrFetchPrefix+k]); ok {
			if g.Fetches == nil {
				g.Fetches = map[string]Fetch{}
			}
			g.Fetches[k] = f
		}
	}
	return g
}

// cleanText keeps the printable ASCII characters of a guest text, trims
// the spaces at the ends, and cuts it to n bytes. A guest is not trusted.
func cleanText(v string, n int) string {
	b := make([]byte, 0, min(len(v), n))
	for i := 0; i < len(v) && len(b) < n; i++ {
		if c := v[i]; c >= 0x20 && c < 0x7f {
			b = append(b, c)
		}
	}
	return strings.TrimSpace(string(b))
}

// parseUsage checks the usage values. A value out of range gives a zero
// Usage: a guest is not trusted, and a wrong shape must not give a
// suggestion.
func parseUsage(p map[string]int64) Usage {
	pm := func(k string) (int64, bool) { v, ok := p[k]; return v, ok && v >= 0 && v <= 1000 }
	mb := func(k string) (int64, bool) { v, ok := p[k]; return v, ok && v >= 0 && v <= 1<<24 } // 16 TiB
	var u Usage
	var ok [8]bool
	u.CPUP50, ok[0] = pm("cpu_p50")
	u.CPUP95, ok[1] = pm("cpu_p95")
	u.CPUMax, ok[2] = pm("cpu_max")
	u.MemP95MB, ok[3] = mb("mem_p95_mb")
	u.MemMaxMB, ok[4] = mb("mem_max_mb")
	u.MemTotalMB, ok[5] = mb("mem_total_mb")
	u.VCPUs = p["vcpus"]
	ok[6] = u.VCPUs >= 1 && u.VCPUs <= 1024
	u.Samples = p["n"]
	ok[7] = u.Samples >= 1 && u.Samples <= maxFact
	for _, b := range ok {
		if !b {
			return Usage{}
		}
	}
	if u.MemTotalMB < 1 || u.MemMaxMB > u.MemTotalMB || u.MemP95MB > u.MemMaxMB || u.CPUP95 > u.CPUMax || u.CPUP50 > u.CPUP95 {
		return Usage{}
	}
	u.IntervalS = max(0, min(p["interval_s"], 3600))
	parseShares(p, &u)
	return u
}

// parseShares reads the CPU shares and the swap totals of a newer agent.
// All must be there and in range, else Shares stays false: the older
// fields stay valid without them.
func parseShares(p map[string]int64, u *Usage) {
	keys := []string{"cpu_avg", "iowait_avg", "iowait_p95", "steal_avg", "steal_p95", "idle_avg", "swap_in_mb", "swap_out_mb"}
	v := make([]int64, len(keys))
	for i, k := range keys {
		x, ok := p[k]
		lim := int64(1000)
		if i >= 6 {
			lim = 1 << 30 // MiB
		}
		if !ok || x < 0 || x > lim {
			return
		}
		v[i] = x
	}
	if v[1] > v[2] || v[3] > v[4] || v[0]+v[1] > 1000+10 { // +10: the integer cuts of the means
		return
	}
	u.Shares = true
	u.CPUAvg, u.IOWaitAvg, u.IOWaitP95, u.StealAvg, u.StealP95, u.IdleAvg, u.SwapInMB, u.SwapOutMB = v[0], v[1], v[2], v[3], v[4], v[5], v[6], v[7]
}

// DiskFullFreeMB and DiskFullPct are the limits of the disk_full class:
// less free space than DiskFullFreeMB, or at least DiskFullPct used.
const (
	DiskFullFreeMB = 256
	DiskFullPct    = 99
)

// DiskFull tells if the guest facts show a full disk: a "No space left
// on device" line, or almost no free space at the end.
func (g Guest) DiskFull() bool {
	return g.ENOSPC > 0 || (g.DiskFreeMB >= 0 && g.DiskFreeMB < DiskFullFreeMB) || g.DiskUsedPct >= DiskFullPct
}

// OOMCause is the cause of the OOM kills of the VM (events.OOM). The kernel
// log comes from the agent. Without it, the counts of the job cgroup come from
// the job profile of the eBPF plugin.
func (g Guest) OOMCause() events.OOMCause {
	o := events.OOM{Log: g.OOMLog, Full: g.OOMFull, UsedMB: g.Usage.MemMaxMB, TotalMB: g.Usage.MemTotalMB}
	if g.Profile != nil && g.Profile.Cg != nil && g.Profile.Cg.Usage != nil {
		o.Kills, o.Limits = int64(g.Profile.Cg.Usage.OOMKill), int64(g.Profile.Cg.Usage.OOM)
	}
	return o.Cause()
}
