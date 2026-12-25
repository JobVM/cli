// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// Quota need: which Compute Engine quotas an install needs, and how much.
//
// The need comes from the configuration: the default job of each
// architecture, the catalog fleets and presets with warm pools, the spot
// strategy, the egress mode and the planned peak of concurrent jobs. The
// machine Sizer gives the machine types that the launcher tries for a
// spec, so the quota families follow the launcher. See docs/quotas.md.

import (
	"cmp"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/jobvm/cli/internal/catalog"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/internal/quotaname"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/machine"
)

// QuotaKey names one quota: a Cloud Quotas quota ID and its dimensions.
type QuotaKey struct {
	ID       string // Cloud Quotas quota ID, for example N2D-CPUS-per-project-region
	Region   string // "" for a global quota
	DimName  string // "vm_family" or "gpu_family"; "" for none
	DimValue string
}

// Dims returns the dimensions for the Cloud Quotas API.
func (k QuotaKey) Dims() map[string]string {
	m := map[string]string{}
	if k.Region != "" {
		m["region"] = k.Region
	}
	if k.DimName != "" {
		m[k.DimName] = k.DimValue
	}
	return m
}

// DimsFlag returns the dimensions in the gcloud --dimensions form.
func (k QuotaKey) DimsFlag() string {
	var p []string
	if k.Region != "" {
		p = append(p, "region="+k.Region)
	}
	if k.DimName != "" {
		p = append(p, k.DimName+"="+k.DimValue)
	}
	return strings.Join(p, ",")
}

// String is a short, readable name: "N2D-CPUS us-central1".
func (k QuotaKey) String() string {
	s := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(k.ID, "-per-project-region"), "-per-project-zone"), "-per-project")
	if k.DimValue != "" {
		s += " " + k.DimValue
	}
	if k.Region != "" {
		s += " " + k.Region
	}
	return s
}

// Plain is the readable name of the quota: "N2D vCPUs, us-central1".
func (k QuotaKey) Plain() string { return quotaname.Text(k.String()) }

// quotaUse is the amount of one quota that one VM uses.
type quotaUse struct {
	Key    QuotaKey
	Metric string // metric name in regions.get / projects.get; "" when Compute does not list it
	Unit   string
	Amount float64
}

// Units of the quotas.
const (
	unitCPU  = "vCPU"
	unitGB   = "GB"
	unitVM   = "VMs"
	unitIP   = "addresses"
	unitGPU  = "GPUs"
	unitIOPS = "IOPS"
	unitMBps = "MiB/s" // the provisioned throughput of Hyperdisk Balanced; the source is in diskfast.go
	global   = ""
	vmFamily = "vm_family"
)

// familyCPU maps a machine family to its regional vCPU quota. A family
// with a Compute metric has its own quota ID. The newer families share
// CPUS-PER-VM-FAMILY-per-project-region with a vm_family dimension; the
// Compute API does not list them, so only the Cloud Quotas API reads them.
// E2 and N1 use the general CPUS quota. Source: gcloud quotas info list
// --service=compute.googleapis.com, 2026-11-21.
var familyCPU = map[string]string{
	"e2": "CPUS", "n1": "CPUS", "n2": "N2_CPUS", "n2d": "N2D_CPUS", "t2d": "T2D_CPUS", "t2a": "T2A_CPUS",
	"c2": "C2_CPUS", "c2d": "C2D_CPUS", "c3": "C3_CPUS", "a2": "A2_CPUS",
	"c3d": vmFamily, "c4": vmFamily, "c4a": vmFamily, "c4d": vmFamily, "n4": vmFamily, "n4d": vmFamily, "n4a": vmFamily,
}

// gpuQuota maps a GPU kind to its regional quota (metric, or the family of
// GPUS-PER-GPU-FAMILY-per-project-region).
var gpuQuota = map[string]struct{ Metric, Family string }{
	"l4": {Metric: "NVIDIA_L4_GPUS"}, "t4": {Metric: "NVIDIA_T4_GPUS"},
	"a100": {Metric: "NVIDIA_A100_GPUS"}, "a100-80gb": {Metric: "NVIDIA_A100_80GB_GPUS"},
	"h100": {Family: "NVIDIA_H100"},
}

// regional makes the use of a regional Compute metric.
func regional(metric, region, unit string, amount float64) quotaUse {
	return quotaUse{Key: QuotaKey{ID: metricQuotaID(metric, region), Region: region}, Metric: metric, Unit: unit, Amount: amount}
}

// metricQuotaID turns a Compute metric into its Cloud Quotas ID:
// N2D_CPUS -> N2D-CPUS-per-project-region.
func metricQuotaID(metric, region string) string {
	id := strings.ReplaceAll(metric, "_", "-")
	if region == global {
		return id + "-per-project"
	}
	return id + "-per-project-region"
}

// QuotaMetricFor returns the Compute metric of a quota ID, or "".
func QuotaMetricFor(id string) string {
	switch {
	case strings.HasPrefix(id, "CPUS-PER-VM-FAMILY"), strings.HasPrefix(id, "GPUS-PER-GPU-FAMILY"), strings.HasPrefix(id, "HDB-"):
		return ""
	case strings.HasSuffix(id, "-per-project-region"):
		return strings.ReplaceAll(strings.TrimSuffix(id, "-per-project-region"), "-", "_")
	case strings.HasSuffix(id, "-per-project"):
		return strings.ReplaceAll(strings.TrimSuffix(id, "-per-project"), "-", "_")
	}
	return ""
}

// uses returns the quotas that one VM of the candidate uses.
func uses(c provider.Candidate, s labels.Spec, region string, spot, externalIP bool, cpu bool) []quotaUse {
	var out []quotaUse
	if cpu {
		switch m := familyCPU[c.Family]; m {
		case "":
			// GPU families (g2, a3) and unknown families: no family check.
		case vmFamily:
			out = append(out, quotaUse{Key: QuotaKey{ID: "CPUS-PER-VM-FAMILY-per-project-region", Region: region,
				DimName: vmFamily, DimValue: strings.ToUpper(c.Family)}, Unit: unitCPU, Amount: float64(c.CPU)})
		default:
			out = append(out, regional(m, region, unitCPU, float64(c.CPU)))
		}
		out = append(out, quotaUse{Key: QuotaKey{ID: "CPUS-ALL-REGIONS-per-project"}, Metric: "CPUS_ALL_REGIONS", Unit: unitCPU, Amount: float64(c.CPU)})
		if spot {
			out = append(out, regional("PREEMPTIBLE_CPUS", region, unitCPU, float64(c.CPU)))
		}
		if s.GPU != "" && c.GPUCount > 0 {
			g := gpuQuota[s.GPU]
			if g.Family != "" {
				out = append(out, quotaUse{Key: QuotaKey{ID: "GPUS-PER-GPU-FAMILY-per-project-region", Region: region,
					DimName: "gpu_family", DimValue: g.Family}, Unit: unitGPU, Amount: float64(c.GPUCount)})
			} else if g.Metric != "" {
				out = append(out, regional(g.Metric, region, unitGPU, float64(c.GPUCount)))
				if spot {
					out = append(out, regional("PREEMPTIBLE_"+g.Metric, region, unitGPU, float64(c.GPUCount)))
				}
			}
			out = append(out, quotaUse{Key: QuotaKey{ID: "GPUS-ALL-REGIONS-per-project"}, Metric: "GPUS_ALL_REGIONS", Unit: unitGPU, Amount: float64(c.GPUCount)})
		}
		if externalIP {
			out = append(out, regional("IN_USE_ADDRESSES", region, unitIP, 1))
		}
	}
	out = append(out, regional("INSTANCES", region, unitVM, 1))
	disk := float64(s.DiskGB)
	switch c.DiskType {
	case "pd-standard":
		out = append(out, regional("DISKS_TOTAL_GB", region, unitGB, disk))
	case "hyperdisk-balanced":
		out = append(out, quotaUse{Key: QuotaKey{ID: "HDB-TOTAL-GB-per-project-region", Region: region}, Unit: unitGB, Amount: disk})
		if machine.AboveBaseline(c.DiskIOPS, c.DiskMBps) {
			// disk=fast or disk_default_iops: the provisioned IOPS and throughput count on
			// their own quotas (docs/quotas.md, "Hyperdisk performance").
			// A disk with the default performance also counts on them;
			// the need leaves that out (not measured).
			out = append(out,
				quotaUse{Key: QuotaKey{ID: hdbIOPS + "-per-project-region", Region: region}, Unit: unitIOPS, Amount: float64(c.DiskIOPS)},
				quotaUse{Key: QuotaKey{ID: hdbThroughput + "-per-project-region", Region: region}, Unit: unitMBps, Amount: float64(c.DiskMBps)})
		}
	default: // pd-balanced, pd-ssd
		out = append(out, regional("SSD_TOTAL_GB", region, unitGB, disk))
	}
	if c.LocalSSDs > 0 {
		gb := float64(c.LocalSSDs * machine.LocalSSDGB)
		out = append(out, regional("LOCAL_SSD_TOTAL_GB", region, unitGB, gb))
		if spot {
			out = append(out, regional("PREEMPTIBLE_LOCAL_SSD_GB", region, unitGB, gb))
		}
		out = append(out, quotaUse{Key: QuotaKey{ID: "LOCAL-SSD-TOTAL-GB-PER-VM-FAMILY-per-project-region", Region: region,
			DimName: vmFamily, DimValue: strings.ToUpper(c.Family)}, Unit: unitGB, Amount: gb})
	}
	return out
}

// QuotaConfig is the install configuration that sets the quota need.
type QuotaConfig struct {
	Region       string
	PeakJobs     int    // concurrent jobs without an own fleet limit (--max-vms)
	CPU          int    // vCPUs of the default job (--vm-cpus); 0: the label default
	DiskGB       int    // boot disk of the default job; 0: the label default
	Families     string // families of the default jobs, "n2d,c4a"; empty: the launcher default per arch
	NoARM        bool   // the install has no arm64 image
	CatalogJSON  string // JOBVM_CATALOG; empty: built-in presets only
	SpotStrategy string // JOBVM_SPOT_STRATEGY; empty: spot-first
	ExternalIP   bool   // egress external_ip: one address per VM
	Sizer        provider.Sizer
}

// Workload is one kind of runner VM in the need.
type Workload struct {
	Name    string
	Spec    labels.Spec
	VMs     int  // VMs at the peak
	Shared  bool // part of the PeakJobs jobs; false: an own limit (fleet max_vms, pool size)
	Default bool // the default x64 job: FAIL when one of it does not fit
	CPU     bool // the VMs run (false: a stopped or suspended pool holds disks only)
	// Suspend: a suspend pool. GCE keeps the memory state of a suspended
	// VM on the "Persistent disk standard (GB)" quota of the region
	// (DISKS_TOTAL_GB), also for a VM with Hyperdisk only (R-SP-4;
	// a study). A Local SSD
	// does not add to it: the pool discards its data at the park
	// (gcp.GCE.Suspend and Stop; docs/quotas.md, fact Q5).
	Suspend bool
	Types   []string
	Err     string
}

// QuotaAlt is a fallback quota of the default job: the launcher tries
// the next machine family when the first one has no quota.
type QuotaAlt struct {
	Key    QuotaKey
	Metric string
	Amount float64
}

// Demand is the need for one quota.
type Demand struct {
	Key    QuotaKey
	Metric string
	Unit   string
	PerJob float64 // one default x64 job; 0: that job does not use this quota
	Peak   float64 // all workloads at their peak
	PerVM  float64 // the largest amount of one shared VM (for "fits N jobs")
	By     []string
	Alts   []QuotaAlt // other families of the default job
}

// QuotaNeed is the result of Needs.
type QuotaNeed struct {
	Config    QuotaConfig
	Workloads []Workload
	Demands   []Demand
}

// Needs computes the quota need of the configuration.
func Needs(cfg QuotaConfig) (*QuotaNeed, error) {
	if cfg.Region == "" {
		cfg.Region = "us-central1"
	}
	if cfg.PeakJobs <= 0 {
		cfg.PeakJobs = 10
	}
	if cfg.Sizer == nil {
		cfg.Sizer = machine.Sizer{}
	}
	cat, err := catalog.Parse([]byte(cfg.CatalogJSON))
	if err != nil {
		return nil, err
	}
	var ws []Workload
	fam := map[string]string{}
	for _, f := range strings.Split(cfg.Families, ",") {
		f = strings.TrimSpace(f)
		if fi, ok := machine.Lookup(f); ok {
			fam[fi.Arch] = strings.Trim(fam[fi.Arch]+"+"+f, "+")
		}
	}
	for _, arch := range []string{"x64", "arm64"} {
		if arch == "arm64" && cfg.NoARM {
			continue
		}
		s := labels.Defaults()
		s.Arch = arch
		if cfg.CPU > 0 {
			s.CPU = cfg.CPU
		}
		if cfg.DiskGB > 0 {
			s.DiskGB = cfg.DiskGB
		}
		s.Family = fam[arch]
		ws = append(ws, Workload{Name: "default " + arch + " job", Spec: s, VMs: cfg.PeakJobs, Shared: true, Default: arch == "x64", CPU: true})
	}
	for _, name := range sortedKeys(cat.Fleets) {
		f := cat.Fleets[name]
		r, err := cat.Resolve([]string{"jobvm/fleet=" + name}, "")
		w := Workload{Name: "fleet " + name, Spec: r.Spec, VMs: f.MaxVMs, CPU: true}
		if err != nil {
			w.Err = err.Error()
		}
		if f.MaxVMs == 0 {
			w.VMs, w.Shared = cfg.PeakJobs, true
		}
		ws = append(ws, w)
	}
	for _, p := range cat.Pools() {
		if p.Fleet != "" && cat.Fleets[p.Fleet] != nil && cat.Fleets[p.Fleet].MaxVMs > 0 {
			continue // the pool VMs are a part of the fleet max_vms
		}
		n := p.Pool.Size
		for _, s := range p.Pool.Schedule {
			n = max(n, s.Size)
		}
		if n == 0 {
			continue
		}
		mode := p.Pool.EffectiveMode()
		spec := p.Spec
		if p.Pool.Spot {
			spec.SetStrategy(labels.StrategySpotFirst)
		} else {
			spec.SetStrategy(labels.StrategyOnDemand)
		}
		ws = append(ws, Workload{Name: "warm pool " + p.Name + " (" + mode + ")", Spec: spec, VMs: n, CPU: mode == "hot", Suspend: mode == "suspend"})
	}

	need := &QuotaNeed{Config: cfg}
	by := map[QuotaKey]*Demand{}
	shared := map[QuotaKey]float64{}
	add := func(u quotaUse, w Workload) *Demand {
		d := by[u.Key]
		if d == nil {
			d = &Demand{Key: u.Key, Metric: u.Metric, Unit: u.Unit}
			by[u.Key] = d
		}
		if w.Shared {
			shared[u.Key] = math.Max(shared[u.Key], u.Amount)
			d.PerVM = math.Max(d.PerVM, u.Amount)
		} else {
			d.Peak += float64(w.VMs) * u.Amount
		}
		if len(d.By) == 0 || d.By[len(d.By)-1] != w.Name {
			d.By = append(d.By, w.Name)
		}
		return d
	}
	for _, w := range ws {
		region := cmp.Or(w.Spec.Region, cfg.Region)
		cands, err := cfg.Sizer.Candidates(w.Spec, region)
		if err != nil || len(cands) == 0 {
			if w.Err == "" && err != nil {
				w.Err = err.Error()
			}
			need.Workloads = append(need.Workloads, w)
			continue
		}
		strategy := w.Spec.Strategy(cfg.SpotStrategy)
		spot := strategy != labels.StrategyOnDemand && !(strategy == labels.StrategySpotShort && w.Spec.MaxRunHours > 1)
		for _, c := range cands {
			w.Types = append(w.Types, c.MachineType)
		}
		first := cands[0]
		for _, u := range uses(first, w.Spec, region, spot, cfg.ExternalIP, w.CPU) {
			d := add(u, w)
			if w.Default {
				d.PerJob = u.Amount
			}
		}
		if w.Suspend && first.RAMGB > 0 {
			add(regional("DISKS_TOTAL_GB", region, unitGB, math.Ceil(first.RAMGB)), w)
		}
		if w.Default {
			// The other families of the default job are fallbacks.
			cpuKey := func(c provider.Candidate) (quotaUse, bool) {
				for _, u := range uses(c, w.Spec, region, false, false, true) {
					if u.Unit == unitCPU && u.Key.ID != "CPUS-ALL-REGIONS-per-project" {
						return u, true
					}
				}
				return quotaUse{}, false
			}
			if fu, ok := cpuKey(first); ok {
				for _, c := range cands[1:] {
					if u, ok := cpuKey(c); ok && u.Key != fu.Key {
						d := by[fu.Key]
						d.Alts = append(d.Alts, QuotaAlt{Key: u.Key, Metric: u.Metric, Amount: u.Amount})
					}
				}
			}
		}
		need.Workloads = append(need.Workloads, w)
	}
	for k, d := range by {
		d.Peak += float64(cfg.PeakJobs) * shared[k]
		need.Demands = append(need.Demands, *d)
	}
	sort.Slice(need.Demands, func(i, j int) bool { return demandLess(need.Demands[i], need.Demands[j]) })
	return need, nil
}

// demandLess sorts CPU quotas first, then the others, each by name.
func demandLess(a, b Demand) bool {
	ra, rb := unitRank(a.Unit), unitRank(b.Unit)
	if ra != rb {
		return ra < rb
	}
	return a.Key.String() < b.Key.String()
}

func unitRank(u string) int {
	switch u {
	case unitCPU:
		return 0
	case unitGPU:
		return 1
	case unitVM:
		return 2
	case unitIP:
		return 3
	}
	return 4
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// num prints a quota number without a fraction when it has none.
func num(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return fmt.Sprintf("%g", v)
}
