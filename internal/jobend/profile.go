// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package jobend

// The job profile: the guest attribute jobvm/profile that the eBPF plugin
// writes at its stop (ebpf/internal/jobprof, docs/ebpf.md "Job profile").
// It has the on-CPU and off-CPU top functions, the scheduler and block
// latency, the package installs, the containers, the test counts, the GPU
// use and the exec trace counts. The controller adds it to job.timeline
// (details key "profile"), and the insights views read it. A guest is
// not trusted: the parser clamps each number, drops a name that is not
// in the expected form, and keeps the lists short. Function names and
// module names stay in the project of the customer; the vendor telemetry
// reads none of them.

import (
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/jsonguard"
)

// AttrProfile is the guest attribute of the job profile.
const AttrProfile = "jobvm/profile"

// DetailProfile is the details key of job.timeline with the job profile.
const DetailProfile = "profile"

// profileShape limits the JSON of a profile before the decode. A real
// profile.json of 30 KB has about 1,000 objects and arrays.
var profileShape = jsonguard.Limits{MaxDepth: 12, MaxContainers: 20_000, MaxValues: 200_000}

// The limits of the profile parser.
const (
	// maxProfileBytes is the largest profile of the guest attribute and
	// of job.timeline (MaxProfileJSON and a margin). profile.json of
	// the bucket has its own limit (MaxProfileFileBytes).
	maxProfileBytes  = 32 << 10
	maxProfileSteps  = 60
	maxJobFrames     = 20
	maxStepFrames    = 10
	maxProfilePkgs   = 64
	maxProfileDisks  = 16
	maxProfileHist   = 64
	maxProfileErrors = 9
	maxErrorLen      = 120
	maxFnLen         = 160
	maxModelLen      = 64
	// maxProfileUS is the largest latency value in microseconds (600 s).
	maxProfileUS = 600e6
)

// The fixed lists of the profile.
var (
	// ProfileParts are the parts of the job profile (labels.ProfileParts).
	ProfileParts  = []string{"cpu-profile", "offcpu", "exec-trace", "disk-io", "sched", "containers", "packages", "tests", "gpu", "flows", "inventory", "build", "cache-use", "udp", "tls-sni", "pmu"}
	profileLangs  = []string{"native", "kernel", "go", "cpython", "v8js", "jvm", "ruby", "php", "dotnet", "perl", "beam", "luajit", "unknown"}
	profileWaits  = []string{"io", "fsync", "net", "lock", "sleep", "child", "pipe", "poll", "page", "preempt", "other"}
	profileMgrs   = []string{"apt", "npm", "pnpm", "yarn", "pip", "uv", "poetry", "go", "maven", "gradle", "cargo", "gem", "composer", "dotnet"}
	devRE         = regexp.MustCompile(`^[a-z0-9]{1,32}$`)
	profileURLRE  = regexp.MustCompile(`^gs://[a-z0-9._-]{3,222}/[A-Za-z0-9._/-]{0,512}$`)
	maxProfileCnt = uint64(maxCount)
)

// ProfileFrame is one function of a profile (jobprof.Frame).
type ProfileFrame struct {
	Fn   string `json:"fn"`
	Mod  string `json:"mod,omitempty"`
	Lang string `json:"lang,omitempty"`
	Wait string `json:"wait,omitempty"`
	MS   int64  `json:"ms"`
}

// ProfileOut is one profile type of the job (jobprof.ProfOut).
type ProfileOut struct {
	Hz      int              `json:"hz,omitempty"`
	Ratio   float64          `json:"ratio,omitempty"`
	Samples uint64           `json:"samples"`
	MS      int64            `json:"ms"`
	Langs   map[string]int64 `json:"langs,omitempty"`
	Waits   map[string]int64 `json:"waits,omitempty"`
	Top     []ProfileFrame   `json:"top,omitempty"`
	Symbols float64          `json:"sym_pct,omitempty"`
}

// ProfileSched is the scheduler part (jobprof.SchedOut).
type ProfileSched struct {
	RunqP50US float64 `json:"runq_p50_us"`
	RunqP95US float64 `json:"runq_p95_us"`
	RunqP99US float64 `json:"runq_p99_us"`
	RunqMaxUS float64 `json:"runq_max_us"`
	Wakeups   uint64  `json:"wakeups"`
	StealPct  float64 `json:"steal_pct"`
	StealMax  float64 `json:"steal_max_pct"`
}

// ProfileDisk is the block latency of one disk (jobprof.DiskLat).
type ProfileDisk struct {
	Dev      string   `json:"dev"`
	Ops      uint64   `json:"ops"`
	ReadOps  uint64   `json:"rd_ops,omitempty"`
	WriteOps uint64   `json:"wr_ops,omitempty"`
	Bytes    uint64   `json:"bytes,omitempty"`
	P50US    float64  `json:"p50_us"`
	P95US    float64  `json:"p95_us"`
	P99US    float64  `json:"p99_us"`
	MaxUS    float64  `json:"max_us"`
	Hist     []uint64 `json:"hist,omitempty"`
}

// ProfilePkg is the install time of one package manager in one step
// (jobprof.PkgOut).
type ProfilePkg struct {
	Mgr    string `json:"mgr"`
	Step   string `json:"step,omitempty"`
	N      int64  `json:"n"`
	WallMS int64  `json:"wall_ms"`
	CPUMS  int64  `json:"cpu_ms"`
	Rx     uint64 `json:"rx"`
	Tx     uint64 `json:"tx,omitempty"`
}

// ProfileDocker is the container part (jobprof.DockerOut).
type ProfileDocker struct {
	Pulls      int64  `json:"pulls"`
	PullMS     int64  `json:"pull_ms"`
	PullBytes  uint64 `json:"pull_bytes,omitempty"`
	NetRx      uint64 `json:"net_rx,omitempty"`
	Containers int64  `json:"containers"`
	Failed     int64  `json:"failed,omitempty"`
	Builds     int64  `json:"builds"`
	BuildMS    int64  `json:"build_ms,omitempty"`
	Cached     int64  `json:"cached,omitempty"`
	Steps      int64  `json:"steps,omitempty"`
}

// ProfileTests is the count of the JUnit results (jobprof.TestsOut). The
// report has no test name.
type ProfileTests struct {
	Files    int64 `json:"files"`
	Tests    int64 `json:"tests"`
	Failures int64 `json:"failures"`
	Errors   int64 `json:"errors"`
	Skipped  int64 `json:"skipped"`
	TimeMS   int64 `json:"time_ms"`
}

// ProfileGPU is the GPU use (jobprof.GPUOut).
type ProfileGPU struct {
	Count      int64   `json:"count"`
	Model      string  `json:"model,omitempty"`
	UtilAvg    float64 `json:"util_avg_pct"`
	UtilP95    float64 `json:"util_p95_pct"`
	MemMaxMB   int64   `json:"mem_max_mb"`
	MemTotalMB int64   `json:"mem_total_mb"`
	Samples    int64   `json:"n"`
}

// ProfileExec is the exec trace part (jobprof.ExecOut).
type ProfileExec struct {
	Execs     uint64 `json:"execs"`
	Procs     uint64 `json:"procs"`
	Dropped   uint64 `json:"dropped,omitempty"`
	MaxDepth  int64  `json:"max_depth,omitempty"`
	PeakRSSMB int64  `json:"peak_rss_mb,omitempty"`
	PeakExe   string `json:"peak_exe,omitempty"`
}

// ProfileStep is the profile of one step (jobprof.StepProf).
type ProfileStep struct {
	Step      string           `json:"step"`
	CPUMS     int64            `json:"cpu_ms,omitempty"`
	CPU       []ProfileFrame   `json:"cpu,omitempty"`
	OffMS     int64            `json:"off_ms,omitempty"`
	Off       []ProfileFrame   `json:"off,omitempty"`
	Waits     map[string]int64 `json:"waits,omitempty"`
	RunqP95US float64          `json:"runq_p95_us,omitempty"`
	StealPct  float64          `json:"steal_pct,omitempty"`
	BlkP95US  float64          `json:"blk_p95_us,omitempty"`
	BlkOps    uint64           `json:"blk_ops,omitempty"`
	RSSMaxMB  int64            `json:"rss_max_mb,omitempty"`
	Pulls     int64            `json:"pulls,omitempty"`
	PullMS    int64            `json:"pull_ms,omitempty"`
	Builds    int64            `json:"builds,omitempty"`
	Cached    int64            `json:"cached,omitempty"`
	BSteps    int64            `json:"bk_steps,omitempty"`
	GPUUtil   float64          `json:"gpu_util_pct,omitempty"`
	Cg        *ProfileCgUsage  `json:"cg,omitempty"`
	// PMU is the CPU counters of the step (part pmu, R10).
	PMU *ProfilePMUCount `json:"pmu,omitempty"`
}

// ProfilePMUCount is the CPU counters of the job processes in a step or
// in the job (jobprof.PMUCount): cycles, instructions and their ratio.
type ProfilePMUCount struct {
	Cycles int64   `json:"cycles"`
	Instr  int64   `json:"instr"`
	IPC    float64 `json:"ipc"`
}

// ProfilePMU is the part pmu (jobprof.PMUOut, R10): the counters of the
// job, the share of the time that the counters ran (RunPct below 100:
// the kernel scaled the values), or the reason of a skip.
type ProfilePMU struct {
	ProfilePMUCount
	RunPct float64 `json:"run_pct,omitempty"`
	Skip   string  `json:"skip,omitempty"`
}

// maxPMUCount is the largest counter value (2^62).
const maxPMUCount = 1 << 62

func (c *ProfilePMUCount) clean() {
	c.Cycles, c.Instr = max(0, min(c.Cycles, maxPMUCount)), max(0, min(c.Instr, maxPMUCount))
	c.IPC = clampF(c.IPC, 16)
}

func (p *ProfilePMU) clean() {
	p.ProfilePMUCount.clean()
	p.RunPct = clampPct(p.RunPct)
	p.Skip = printable(p.Skip, 120)
}

// ProfileCgUsage is the cgroup accounting of a step or of the job
// (cgstat.Usage, docs/ebpf.md "Cgroup of the job"). The memory values
// are MiB; PeakMB has the page cache, AnonMB does not.
type ProfileCgUsage struct {
	PeakMB  int64            `json:"peak_mb"`
	PeakSrc string           `json:"peak_src,omitempty"` // reset (exact) or sampled
	AnonMB  int64            `json:"anon_mb,omitempty"`
	FileMB  int64            `json:"file_mb,omitempty"`
	KernMB  int64            `json:"kern_mb,omitempty"`
	OOM     uint64           `json:"oom,omitempty"`
	OOMKill uint64           `json:"oom_kill,omitempty"`
	Refault uint64           `json:"refault,omitempty"`
	PgScan  uint64           `json:"pgscan,omitempty"`
	PgSteal uint64           `json:"pgsteal,omitempty"`
	CPUMS   int64            `json:"cpu_ms"`
	UserMS  int64            `json:"usr_ms,omitempty"`
	SysMS   int64            `json:"sys_ms,omitempty"`
	ThrN    uint64           `json:"thr_n,omitempty"`
	ThrMS   int64            `json:"thr_ms,omitempty"`
	RdB     uint64           `json:"rd_b,omitempty"`
	WrB     uint64           `json:"wr_b,omitempty"`
	RdOps   uint64           `json:"rd_ops,omitempty"`
	WrOps   uint64           `json:"wr_ops,omitempty"`
	StallMS map[string]int64 `json:"stall_ms,omitempty"`
}

// ProfileCgVictim is a process that an OOM killer killed (cgstat.Victim):
// from the kernel log (src kmsg), from the tracepoint oom:mark_victim
// (src bpf: the pid and the tool; S1), or from both (bpf+kmsg).
type ProfileCgVictim struct {
	Step    string `json:"step,omitempty"`
	Exe     string `json:"exe"`
	AnonMB  int64  `json:"anon_mb,omitempty"`
	Pid     int64  `json:"pid,omitempty"`
	Tool    string `json:"tool,omitempty"`
	Outside bool   `json:"outside,omitempty"`
	Src     string `json:"src,omitempty"`
}

// cgVictimSrcs are the sources of a victim record.
var cgVictimSrcs = []string{"bpf", "kmsg", "bpf+kmsg"}

// maxCgVictimExe is the longest executable name of a victim (the plugin
// cuts at 64 bytes; a kmsg name has at most 15).
const maxCgVictimExe = 64

// FirstVictim returns the OOM victim for the failure details: the first
// victim in the job, else the first victim. ok is false without one.
func (c *ProfileCg) FirstVictim() (ProfileCgVictim, bool) {
	if c == nil || len(c.Victims) == 0 {
		return ProfileCgVictim{}, false
	}
	for _, v := range c.Victims {
		if !v.Outside {
			return v, true
		}
	}
	return c.Victims[0], true
}

// ProfileCg is the job part of the cgroup accounting (cgstat.Job).
type ProfileCg struct {
	Cgroup  string            `json:"cgroup,omitempty"`
	Reset   bool              `json:"reset"`
	Docker  bool              `json:"docker"`
	Usage   *ProfileCgUsage   `json:"usage,omitempty"`
	Victims []ProfileCgVictim `json:"oom_victims,omitempty"`
	Note    string            `json:"note,omitempty"`
}

// The limits of the cgroup part.
const (
	maxCgMB      = 1 << 24 // 16 TiB
	maxCgVictims = 5
	maxCgNote    = 120
	// cgSlice is the last part of the cgroup path of the report
	// (cgstat.Slice; on a VM the path is /jobvm.slice/jobvm-job.slice).
	cgSlice = "/jobvm-job.slice"
)

// cgPathRE is a cgroup path of the report: at most 8 parts of plain
// characters.
var cgPathRE = regexp.MustCompile(`^(/[A-Za-z0-9_.@-]{1,64}){1,8}$`)

// cgToolRE is a tool name of the tracker (for example gradle, node).
var cgToolRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,31}$`)

// cgStallKeys are the stall time keys of the cgroup part (cgstat.PSIKeys).
var cgStallKeys = []string{"cpu_some", "cpu_full", "mem_some", "mem_full", "io_some", "io_full"}

func clampCgMB(v int64) int64 { return max(0, min(v, maxCgMB)) }

func (u *ProfileCgUsage) clean() {
	u.PeakMB, u.AnonMB, u.FileMB, u.KernMB = clampCgMB(u.PeakMB), clampCgMB(u.AnonMB), clampCgMB(u.FileMB), clampCgMB(u.KernMB)
	if u.PeakSrc != "reset" && u.PeakSrc != "sampled" {
		u.PeakSrc = ""
	}
	for _, c := range []*uint64{&u.OOM, &u.OOMKill, &u.Refault, &u.PgScan, &u.PgSteal, &u.ThrN, &u.RdB, &u.WrB, &u.RdOps, &u.WrOps} {
		*c = min(*c, maxProfileCnt)
	}
	u.CPUMS, u.UserMS, u.SysMS, u.ThrMS = clampBig(u.CPUMS), clampBig(u.UserMS), clampBig(u.SysMS), clampBig(u.ThrMS)
	u.StallMS = cleanKeyed(u.StallMS, cgStallKeys)
}

func (c *ProfileCg) clean() {
	if !cgPathRE.MatchString(c.Cgroup) || !strings.HasSuffix(c.Cgroup, cgSlice) || strings.Contains(c.Cgroup, "..") {
		c.Cgroup = ""
	}
	if c.Usage != nil {
		c.Usage.clean()
	}
	vs := c.Victims[:0]
	for _, v := range c.Victims {
		if len(vs) >= maxCgVictims || (v.Step != "" && !validStepID(v.Step)) {
			continue
		}
		if v.Exe = printable(v.Exe, maxCgVictimExe); v.Exe == "" {
			continue
		}
		v.AnonMB = clampCgMB(v.AnonMB)
		v.Pid = max(0, min(v.Pid, 1<<22)) // pid_max is at most 2^22
		if !cgToolRE.MatchString(v.Tool) {
			v.Tool = ""
		}
		if !slices.Contains(cgVictimSrcs, v.Src) {
			v.Src = ""
		}
		vs = append(vs, v)
	}
	c.Victims = nil
	if len(vs) > 0 {
		c.Victims = vs
	}
	c.Note = printable(c.Note, maxCgNote)
}

// ProfileNetDest is one destination of the flow part (jobprof.NetDest):
// a registrable domain (eTLD+1), never a raw host name.
type ProfileNetDest struct {
	Domain     string `json:"domain"`
	Tx         int64  `json:"tx"`
	Rx         int64  `json:"rx"`
	Conns      int64  `json:"conns"`
	Failed     int64  `json:"failed,omitempty"`
	Superseded int64  `json:"superseded,omitempty"`
	MS         int64  `json:"ms"`
}

// ProfileNet is the flow part of the profile (jobprof.NetOut, D1 of
// docs/research/data-instrumentation-2026-11.md): the size of the flow
// file net.jsonl.gz (FileBytes: the operator picks a size limit from
// it) and the 10 domains with the most bytes. The raw host names are
// only in the file, in the profiles bucket.
type ProfileNet struct {
	Flows     int64            `json:"flows"`
	Dropped   int64            `json:"dropped,omitempty"`
	FileBytes int64            `json:"file_bytes"`
	RawBytes  int64            `json:"raw_bytes"`
	Hosts     int64            `json:"hosts"`
	Domains   int64            `json:"domains"`
	Top       []ProfileNetDest `json:"top,omitempty"`
	// Names are the other domains (not in Top), at most maxNetNames
	// (jobprof.NetOut.Names; docs/egress-baseline.md).
	Names []string `json:"names,omitempty"`
}

// maxNetNames is the most other domains of the flow part.
const maxNetNames = 50

// maxNetDomains is the most domains of the flow part.
const maxNetDomains = 10

// netDomainRE is a registrable domain: 2 to 5 labels of lower-case
// letters, digits and "-". netDomainIP is an IPv4 address (refused).
var (
	netDomainRE = regexp.MustCompile(`^[a-z0-9-]{1,63}(\.[a-z0-9-]{1,63}){1,4}$`)
	netDomainIP = regexp.MustCompile(`^[0-9.]+$`)
	// netDomainTags are the domain names of a connection without a DNS
	// name (jobprof.DomainNoDNS, DomainPrivate, DomainOther).
	netDomainTags = []string{"(no-dns)", "(private)", "(other)"}
)

func validNetDomain(d string) bool {
	if slices.Contains(netDomainTags, d) {
		return true
	}
	return len(d) <= 253 && netDomainRE.MatchString(d) && !netDomainIP.MatchString(d)
}

func (n *ProfileNet) clean() {
	c := func(v int64) int64 { return max(0, min(v, int64(maxProfileCnt))) }
	n.Flows, n.FileBytes, n.RawBytes, n.Hosts, n.Domains = c(n.Flows), c(n.FileBytes), c(n.RawBytes), c(n.Hosts), c(n.Domains)
	n.Dropped = c(n.Dropped)
	top := n.Top[:0]
	for _, d := range n.Top {
		if len(top) >= maxNetDomains || !validNetDomain(d.Domain) {
			continue
		}
		d.Tx, d.Rx, d.Conns, d.Failed, d.Superseded = c(d.Tx), c(d.Rx), c(d.Conns), c(d.Failed), c(d.Superseded)
		d.MS = clampBig(d.MS)
		top = append(top, d)
	}
	n.Top = nil
	if len(top) > 0 {
		n.Top = top
	}
	names := n.Names[:0]
	for _, d := range n.Names {
		if len(names) >= maxNetNames || !validNetDomain(d) || slices.Contains(names, d) {
			continue
		}
		names = append(names, d)
	}
	n.Names = nil
	if len(names) > 0 {
		n.Names = names
	}
}

// ProfileUDPDest is one destination of the part "udp" (jobprof.UDPDest):
// a registrable domain and a kind (quic, dns or udp).
type ProfileUDPDest struct {
	Domain string `json:"domain"`
	Kind   string `json:"kind"`
	Tx     int64  `json:"tx"`
	Rx     int64  `json:"rx"`
	Pkts   int64  `json:"pkts"`
}

// ProfileUDP is the part "udp" (jobprof.UDPOut, R8): the UDP payload
// bytes of the job and the 10 largest destinations.
type ProfileUDP struct {
	Tx     int64            `json:"tx"`
	Rx     int64            `json:"rx"`
	TxPkts int64            `json:"tx_pkts"`
	RxPkts int64            `json:"rx_pkts"`
	QUIC   int64            `json:"quic_pkts,omitempty"`
	LoTx   int64            `json:"lo_tx,omitempty"`
	LoRx   int64            `json:"lo_rx,omitempty"`
	Dests  int64            `json:"dests"`
	Full   bool             `json:"full,omitempty"`
	Top    []ProfileUDPDest `json:"top,omitempty"`
}

// udpKinds are the kinds of a UDP destination (jobprof.UDPKinds).
var udpKinds = []string{"quic", "dns", "udp"}

func (u *ProfileUDP) clean() {
	c := func(v int64) int64 { return max(0, min(v, int64(maxProfileCnt))) }
	u.Tx, u.Rx, u.TxPkts, u.RxPkts, u.QUIC = c(u.Tx), c(u.Rx), c(u.TxPkts), c(u.RxPkts), c(u.QUIC)
	u.LoTx, u.LoRx, u.Dests = c(u.LoTx), c(u.LoRx), c(u.Dests)
	top := u.Top[:0]
	for _, d := range u.Top {
		if len(top) >= maxNetDomains || !validNetDomain(d.Domain) || !slices.Contains(udpKinds, d.Kind) {
			continue
		}
		d.Tx, d.Rx, d.Pkts = c(d.Tx), c(d.Rx), c(d.Pkts)
		top = append(top, d)
	}
	u.Top = nil
	if len(top) > 0 {
		u.Top = top
	}
}

// ProfileTLSDest is one registrable domain of the TLS server names.
type ProfileTLSDest struct {
	Domain string `json:"domain"`
	Hellos int64  `json:"hellos"`
}

// ProfileTLS is the part "tls-sni" (jobprof.TLSOut, R8): the counts of
// the TLS ClientHellos and the 10 domains with the most hellos. The raw
// server names are only in the flow file.
type ProfileTLS struct {
	Hellos     int64            `json:"hellos"`
	NoSNI      int64            `json:"no_sni,omitempty"`
	Truncated  int64            `json:"truncated,omitempty"`
	Lo         int64            `json:"lo,omitempty"`
	Names      int64            `json:"names"`
	Joined     int64            `json:"joined"`
	NamedBySNI int64            `json:"named_by_sni,omitempty"`
	Mismatch   int64            `json:"mismatch,omitempty"`
	ALPN       map[string]int64 `json:"alpn,omitempty"`
	Dropped    int64            `json:"dropped,omitempty"`
	Top        []ProfileTLSDest `json:"top,omitempty"`
}

// tlsALPN are the ALPN keys of the part (tlssni.cleanProto, "none").
var tlsALPN = []string{"h2", "http/1.1", "http/1.0", "h3", "acme-tls/1", "grpc-exp", "other", "none"}

func (t *ProfileTLS) clean() {
	c := func(v int64) int64 { return max(0, min(v, int64(maxProfileCnt))) }
	t.Hellos, t.NoSNI, t.Truncated, t.Lo, t.Names = c(t.Hellos), c(t.NoSNI), c(t.Truncated), c(t.Lo), c(t.Names)
	t.Joined, t.NamedBySNI, t.Mismatch, t.Dropped = c(t.Joined), c(t.NamedBySNI), c(t.Mismatch), c(t.Dropped)
	for k, v := range t.ALPN {
		if !slices.Contains(tlsALPN, k) {
			delete(t.ALPN, k)
			continue
		}
		t.ALPN[k] = c(v)
	}
	if len(t.ALPN) == 0 {
		t.ALPN = nil
	}
	top := t.Top[:0]
	for _, d := range t.Top {
		if len(top) >= maxNetDomains || !validNetDomain(d.Domain) {
			continue
		}
		d.Hellos = c(d.Hellos)
		top = append(top, d)
	}
	t.Top = nil
	if len(top) > 0 {
		t.Top = top
	}
}

// The job-end inventory (jobprof.InvOut, D8 of
// docs/research/data-instrumentation-2026-11.md, docs/ebpf.md "Job-end
// inventory"). The full list of the packages and images is only in the
// file inventory.json.gz of the profiles bucket. The report has the
// folder sizes, the counts and the action refs.

// InvSizes are the folder labels of the inventory (jobprof.Size*).
var InvSizes = []string{"work", "workspace", "home_cache", "npm", "go_mod", "gradle", "m2", "cargo", "toolcache", "tmp",
	"docker_images", "docker_volumes", "docker_build_cache"}

// InvCacheSizes are the tool cache folders (their sum is
// job_facts.size_caches_bytes).
var InvCacheSizes = []string{"home_cache", "npm", "go_mod", "gradle", "m2", "cargo"}

// InvEcosystems are the package ecosystems of the inventory.
var InvEcosystems = []string{"deb", "npm", "pypi", "go", "maven", "cargo", "rubygems", "nuget", "composer"}

// maxInvActions is the most action refs of the inventory part.
const maxInvActions = 30

var (
	// invActionRE is OWNER/REPO of an action; invRefRE is a tag, a
	// branch or a commit SHA.
	invActionRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	invRefRE    = regexp.MustCompile(`^[A-Za-z0-9_.+/-]{1,128}$`)
	invSHARE    = regexp.MustCompile(`^[0-9a-f]{40}$|^[0-9a-f]{64}$`)
)

// PinnedRef tells if an action ref is a full commit SHA.
func PinnedRef(ref string) bool { return invSHARE.MatchString(ref) }

// ProfileAction is one action ref of the job (jobprof.Action).
type ProfileAction struct {
	Name   string `json:"name"`
	Ref    string `json:"ref"`
	Pinned bool   `json:"pinned"`
}

// ProfileEco is one package ecosystem of the job (jobprof.EcoOut).
type ProfileEco struct {
	Eco      string `json:"eco"`
	Pkgs     int64  `json:"pkgs"`
	Installs int64  `json:"installs,omitempty"`
	Rx       int64  `json:"rx,omitempty"`
}

// ProfileInv is the inventory part of the profile (jobprof.InvOut).
type ProfileInv struct {
	FileBytes int64 `json:"file_bytes"`
	RawBytes  int64 `json:"raw_bytes"`
	DurMS     int64 `json:"dur_ms"`
	// ScanCut: the size scan of a folder stopped at its time budget (3
	// s); SizesCut names the folders, and their sizes are lower bounds.
	// It is not a cut of inventory.json.gz (files_cut has that).
	ScanCut bool `json:"scan_cut,omitempty"`
	// OldCut is the name of ScanCut in a plugin of 2026-11-27 or older;
	// clean moves it to ScanCut.
	OldCut    bool             `json:"cut,omitempty"`
	DiskBytes int64            `json:"disk_bytes,omitempty"`
	DiskUsed  int64            `json:"disk_used,omitempty"`
	Sizes     map[string]int64 `json:"sizes,omitempty"`
	SizesCut  []string         `json:"sizes_cut,omitempty"`
	Actions   int64            `json:"actions"`
	Unpinned  int64            `json:"unpinned"`
	Act       []ProfileAction  `json:"act,omitempty"`
	Pkgs      int64            `json:"pkgs"`
	Eco       []ProfileEco     `json:"eco,omitempty"`
	Images    int64            `json:"images"`
}

func (v *ProfileInv) clean() {
	v.ScanCut, v.OldCut = v.ScanCut || v.OldCut, false
	c := func(x int64) int64 { return max(0, min(x, int64(maxProfileCnt))) }
	v.FileBytes, v.RawBytes, v.DurMS = c(v.FileBytes), c(v.RawBytes), clampMS(v.DurMS)
	v.DiskBytes, v.DiskUsed = c(v.DiskBytes), c(v.DiskUsed)
	v.Actions, v.Unpinned, v.Pkgs, v.Images = c(v.Actions), c(v.Unpinned), c(v.Pkgs), c(v.Images)
	v.Unpinned = min(v.Unpinned, v.Actions)
	sizes := map[string]int64{}
	for k, x := range v.Sizes {
		if slices.Contains(InvSizes, k) {
			sizes[k] = c(x)
		}
	}
	v.Sizes = nil
	if len(sizes) > 0 {
		v.Sizes = sizes
	}
	var cut []string
	for _, k := range v.SizesCut {
		if slices.Contains(InvSizes, k) && !slices.Contains(cut, k) {
			cut = append(cut, k)
		}
	}
	v.SizesCut = cut
	var act []ProfileAction
	for _, a := range v.Act {
		if len(act) >= maxInvActions || !invActionRE.MatchString(a.Name) || !invRefRE.MatchString(a.Ref) ||
			strings.Contains(a.Ref, "..") {
			continue
		}
		// The controller sets the flag: a guest is not trusted.
		a.Pinned = PinnedRef(a.Ref)
		act = append(act, a)
	}
	v.Act = act
	var eco []ProfileEco
	for _, e := range v.Eco {
		if !slices.Contains(InvEcosystems, e.Eco) || slices.ContainsFunc(eco, func(x ProfileEco) bool { return x.Eco == e.Eco }) {
			continue
		}
		e.Pkgs, e.Installs, e.Rx = c(e.Pkgs), c(e.Installs), c(e.Rx)
		eco = append(eco, e)
	}
	v.Eco = eco
}

// CacheBytes is the sum of the tool cache folders.
func (v *ProfileInv) CacheBytes() int64 {
	var n int64
	for _, k := range InvCacheSizes {
		n += v.Sizes[k]
	}
	return n
}

// Profile is the job profile (jobprof.Report).
type Profile struct {
	V      int            `json:"v"`
	Parts  []string       `json:"parts"`
	CPU    *ProfileOut    `json:"cpu,omitempty"`
	OffCPU *ProfileOut    `json:"offcpu,omitempty"`
	Sched  *ProfileSched  `json:"sched,omitempty"`
	Disks  []ProfileDisk  `json:"disks,omitempty"`
	Pkgs   []ProfilePkg   `json:"pkgs,omitempty"`
	Docker *ProfileDocker `json:"docker,omitempty"`
	Tests  *ProfileTests  `json:"tests,omitempty"`
	GPU    *ProfileGPU    `json:"gpu,omitempty"`
	Exec   *ProfileExec   `json:"exec,omitempty"`
	Steps  []ProfileStep  `json:"steps,omitempty"`
	Cg     *ProfileCg     `json:"cg,omitempty"`
	Net    *ProfileNet    `json:"net,omitempty"`
	UDP    *ProfileUDP    `json:"udp,omitempty"`
	TLS    *ProfileTLS    `json:"tls,omitempty"`
	Inv    *ProfileInv    `json:"inv,omitempty"`
	PMU    *ProfilePMU    `json:"pmu,omitempty"`
	Build  *ProfileBuild  `json:"build,omitempty"`
	// CacheUse is the cache content use part (D5, cacheuse.go).
	CacheUse *ProfileCacheUse `json:"cache_use,omitempty"`
	URL      string           `json:"url,omitempty"`
	Errors   []string         `json:"errors,omitempty"`
	// FilesCut names the per-job files at their size limit
	// (FileCutNames) with the dropped count.
	FilesCut map[string]int64 `json:"files_cut,omitempty"`
	Cut      bool             `json:"cut,omitempty"`
	Dropped  int64            `json:"dropped,omitempty"`
}

// clampCount clamps a count to 0..maxCount.
func clampCount(v int64) int64 { return max(0, min(v, maxCount)) }

// clampBig clamps a CPU or off-CPU time: the sum over many CPUs can be
// larger than the job time.
func clampBig(v int64) int64 { return max(0, min(v, MaxFactMS*64)) }

func clampPct(v float64) float64 { return clampF(v, 100) }

func clampUS(v float64) float64 { return clampF(v, maxProfileUS) }

// printable cuts s to n bytes on a rune boundary. A control character or
// an invalid byte becomes "?".
func printable(s string, n int) string {
	var b strings.Builder
	for _, r := range s {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			r = '?'
		}
		if b.Len()+utf8.RuneLen(r) > n {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func cleanFrames(in []ProfileFrame, n int) []ProfileFrame {
	out := in[:0]
	for _, f := range in {
		if len(out) >= n {
			break
		}
		f.Fn = printable(f.Fn, maxFnLen)
		if f.Fn == "" {
			continue
		}
		f.Mod = plainName(f.Mod)
		if !slices.Contains(profileLangs, f.Lang) {
			f.Lang = ""
		}
		if !slices.Contains(profileWaits, f.Wait) {
			f.Wait = ""
		}
		f.MS = clampBig(f.MS)
		out = append(out, f)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// cleanKeyed keeps the keys of the list and clamps the values.
func cleanKeyed(m map[string]int64, keys []string) map[string]int64 {
	out := map[string]int64{}
	for k, v := range m {
		if slices.Contains(keys, k) {
			out[k] = clampBig(v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (o *ProfileOut) clean() {
	o.Hz = max(0, min(o.Hz, 10000))
	if math.IsNaN(o.Ratio) || o.Ratio < 0 || o.Ratio > 1 {
		o.Ratio = 0
	}
	o.Samples = min(o.Samples, maxProfileCnt)
	o.MS = clampBig(o.MS)
	o.Langs = cleanKeyed(o.Langs, profileLangs)
	o.Waits = cleanKeyed(o.Waits, profileWaits)
	o.Top = cleanFrames(o.Top, maxJobFrames)
	o.Symbols = clampPct(o.Symbols)
}

func (st *ProfileStep) clean() {
	st.CPUMS, st.OffMS = clampBig(st.CPUMS), clampBig(st.OffMS)
	st.CPU, st.Off = cleanFrames(st.CPU, maxStepFrames), cleanFrames(st.Off, maxStepFrames)
	st.Waits = cleanKeyed(st.Waits, profileWaits)
	st.RunqP95US, st.BlkP95US = clampUS(st.RunqP95US), clampUS(st.BlkP95US)
	st.StealPct, st.GPUUtil = clampPct(st.StealPct), clampPct(st.GPUUtil)
	st.BlkOps = min(st.BlkOps, maxProfileCnt)
	st.RSSMaxMB = max(0, min(st.RSSMaxMB, 1<<24))
	st.Pulls, st.Builds, st.Cached, st.BSteps = clampFact(st.Pulls), clampFact(st.Builds), clampFact(st.Cached), clampFact(st.BSteps)
	st.PullMS = clampBig(st.PullMS)
	if st.Cg != nil {
		st.Cg.clean()
	}
	if st.PMU != nil {
		st.PMU.clean()
	}
}

// ProfileOf reads the job profile of a job.timeline record. ok is false
// without a profile.
func ProfileOf(r events.Record) (Profile, bool) {
	v, ok := r.Details[DetailProfile]
	if !ok || v == nil {
		return Profile{}, false
	}
	b, err := json.Marshal(v)
	if err != nil {
		return Profile{}, false
	}
	return ParseProfile(string(b))
}

// ParseProfile parses and checks a job profile. ok is false for a bad
// report.
func ParseProfile(s string) (Profile, bool) { return parseProfile(s, maxProfileBytes) }

func parseProfile(s string, limit int) (Profile, bool) {
	if s == "" || len(s) > limit {
		return Profile{}, false
	}
	// A job can write profile.json. A file with many small objects or
	// deep nesting is refused before the decode (F-07 of
	// docs/research/security-review-2026-11-27.md).
	if jsonguard.Check(s, profileShape) != nil {
		return Profile{}, false
	}
	var p Profile
	if err := json.Unmarshal([]byte(s), &p); err != nil || p.V != 1 {
		return Profile{}, false
	}
	parts := []string{}
	for _, x := range p.Parts {
		if slices.Contains(ProfileParts, x) && !slices.Contains(parts, x) {
			parts = append(parts, x)
		}
	}
	p.Parts = parts
	for _, o := range []*ProfileOut{p.CPU, p.OffCPU} {
		if o != nil {
			o.clean()
		}
	}
	if c := p.Sched; c != nil {
		c.RunqP50US, c.RunqP95US, c.RunqP99US, c.RunqMaxUS = clampUS(c.RunqP50US), clampUS(c.RunqP95US), clampUS(c.RunqP99US), clampUS(c.RunqMaxUS)
		c.Wakeups = min(c.Wakeups, maxProfileCnt)
		c.StealPct, c.StealMax = clampPct(c.StealPct), clampPct(c.StealMax)
	}
	disks := p.Disks[:0]
	for _, d := range p.Disks {
		if len(disks) >= maxProfileDisks || !devRE.MatchString(d.Dev) {
			continue
		}
		d.Ops, d.ReadOps, d.WriteOps, d.Bytes = min(d.Ops, maxProfileCnt), min(d.ReadOps, maxProfileCnt), min(d.WriteOps, maxProfileCnt), min(d.Bytes, maxProfileCnt)
		d.P50US, d.P95US, d.P99US, d.MaxUS = clampUS(d.P50US), clampUS(d.P95US), clampUS(d.P99US), clampUS(d.MaxUS)
		if len(d.Hist) > maxProfileHist {
			d.Hist = d.Hist[:maxProfileHist]
		}
		for i := range d.Hist {
			d.Hist[i] = min(d.Hist[i], maxProfileCnt)
		}
		disks = append(disks, d)
	}
	p.Disks = disks
	pkgs := p.Pkgs[:0]
	for _, k := range p.Pkgs {
		if len(pkgs) >= maxProfilePkgs || !slices.Contains(profileMgrs, k.Mgr) || (k.Step != "" && !validStepID(k.Step)) {
			continue
		}
		k.N, k.WallMS, k.CPUMS = clampFact(k.N), clampMS(k.WallMS), clampBig(k.CPUMS)
		k.Rx, k.Tx = min(k.Rx, maxProfileCnt), min(k.Tx, maxProfileCnt)
		pkgs = append(pkgs, k)
	}
	p.Pkgs = pkgs
	if d := p.Docker; d != nil {
		d.Pulls, d.Containers, d.Failed, d.Builds = clampFact(d.Pulls), clampFact(d.Containers), clampFact(d.Failed), clampFact(d.Builds)
		d.Cached, d.Steps = clampFact(d.Cached), clampFact(d.Steps)
		d.PullMS, d.BuildMS = clampBig(d.PullMS), clampBig(d.BuildMS)
		d.PullBytes, d.NetRx = min(d.PullBytes, maxProfileCnt), min(d.NetRx, maxProfileCnt)
	}
	if t := p.Tests; t != nil {
		t.Files, t.Tests, t.Failures = clampCount(t.Files), clampCount(t.Tests), clampCount(t.Failures)
		t.Errors, t.Skipped, t.TimeMS = clampCount(t.Errors), clampCount(t.Skipped), clampBig(t.TimeMS)
	}
	if g := p.GPU; g != nil {
		g.Count, g.Samples = max(0, min(g.Count, 64)), clampFact(g.Samples)
		g.Model = printable(g.Model, maxModelLen)
		g.UtilAvg, g.UtilP95 = clampPct(g.UtilAvg), clampPct(g.UtilP95)
		g.MemMaxMB, g.MemTotalMB = max(0, min(g.MemMaxMB, 1<<24)), max(0, min(g.MemTotalMB, 1<<24))
	}
	if e := p.Exec; e != nil {
		e.Execs, e.Procs, e.Dropped = min(e.Execs, maxProfileCnt), min(e.Procs, maxProfileCnt), min(e.Dropped, maxProfileCnt)
		e.MaxDepth = max(0, min(e.MaxDepth, 10000))
		e.PeakRSSMB = max(0, min(e.PeakRSSMB, 1<<24))
		e.PeakExe = plainName(e.PeakExe)
	}
	steps := p.Steps[:0]
	for _, st := range p.Steps {
		if len(steps) >= maxProfileSteps || !validStepID(st.Step) {
			continue
		}
		st.clean()
		steps = append(steps, st)
	}
	p.Steps = steps
	if p.Cg != nil {
		p.Cg.clean()
	}
	if p.UDP != nil {
		p.UDP.clean()
	}
	if p.PMU != nil {
		p.PMU.clean()
	}
	if p.TLS != nil {
		p.TLS.clean()
	}
	if p.Net != nil {
		p.Net.clean()
	}
	if p.Inv != nil {
		p.Inv.clean()
	}
	if p.Build != nil {
		p.Build.clean()
	}
	if p.CacheUse != nil {
		p.CacheUse.clean()
	}
	p.cleanCut()
	if !profileURLRE.MatchString(p.URL) || strings.Contains(p.URL, "..") {
		p.URL = ""
	}
	errs := []string{}
	for _, e := range p.Errors {
		if len(errs) >= maxProfileErrors {
			break
		}
		if e = printable(e, maxErrorLen); e != "" {
			errs = append(errs, e)
		}
	}
	p.Errors = nil
	if len(errs) > 0 {
		p.Errors = errs
	}
	return p, true
}
