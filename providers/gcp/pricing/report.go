// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pricing

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jobvm/cli/providers/gcp/machine"
)

// The assumptions of the job cost tables.
const (
	// StartSec is the billed VM time before the job starts. Measured
	// medians: queue to start p50 33 s (docs/start-time.md); spot VM life
	// minus job time 28.3 s (c4a-standard-1) to 38.2 s (e2-small)
	// (a study).
	StartSec = 30
	// MinBillSec is the Compute Engine minimum: vCPU and memory are billed
	// per second, at least 1 minute.
	MinBillSec = 60
	// BootDiskGB is the default boot disk of a label (disk=75).
	BootDiskGB = 75
	// RunCPU and RunGiB are the main Cloud Run shape of the comparison.
	RunCPU = 1
	RunGiB = 2
	// RunHalfCPU and RunHalfGiB are the small Cloud Run shape (gen1 only).
	RunHalfCPU = 0.5
	RunHalfGiB = 1
)

// The measured Cloud Run overheads of a JobVM job (runner start and exit),
// a study, 2026-11-22.
const (
	// RunRequestOverheadSec is the request time minus the job time of the
	// service mode (median: a 5 s job has a 12.3 s request).
	RunRequestOverheadSec = 7.3
	// RunStartStopSec is the billed instance start and shutdown per job of
	// the service mode (measured 0.4 to 3 s; the research uses 2 s).
	RunStartStopSec = 2.0
	// RunJobOverheadSec is the container life minus the job time of a
	// Cloud Run job (median: a 5 s job has a 12.2 s container life).
	RunJobOverheadSec = 7.2
	// RunMinBillSec is the minimum of Cloud Run Jobs and of instance-based
	// billing: "with a minimum of 1 minute" (Cloud Run pricing page, quoted
	// in the research). Request-based billing has no minimum.
	RunMinBillSec = 60
)

// RunRequestBilledSec is the billed time of a request-based service job:
// job + request overhead + start and shutdown, in 100 ms steps.
func RunRequestBilledSec(sec float64) float64 {
	return math.Ceil((sec+RunRequestOverheadSec+RunStartStopSec)*10-1e-9) / 10
}

// RunInstanceBilledSec is the billed time of an instance-based service
// job: as request-based, but at least RunMinBillSec.
func RunInstanceBilledSec(sec float64) float64 {
	return math.Max(RunMinBillSec, RunRequestBilledSec(sec))
}

// RunJobBilledSec is the billed time of a Cloud Run job (one task):
// container life, at least RunMinBillSec.
func RunJobBilledSec(sec float64) float64 {
	return math.Max(RunMinBillSec, math.Ceil((sec+RunJobOverheadSec)*10-1e-9)/10)
}

// The Cloud Run free tier is not in the Catalog API (the CPU and memory
// SKUs have one price tier from 0). These values come from the Cloud Run
// pricing page (docs/cost.md, web search summary, 2026-11-22). The free
// tier is per billing account and month.
const (
	RunFreeRequestCPUSec  = 180000 // request-based billing
	RunFreeRequestGiBSec  = 360000
	RunFreeInstanceCPUSec = 240000 // instance-based billing
	RunFreeInstanceGiBSec = 450000
)

// DocRegions are the regions of docs/prices.md.
var DocRegions = []string{"us-central1", "us-east1", "europe-west1", "europe-west4", "europe-central2", "asia-southeast1"}

// DocCPUs are the vCPU counts of the shape tables.
var DocCPUs = []int{2, 4, 8, 16}

// JobMinutes are the job lengths of the shape tables.
var JobMinutes = []float64{1, 5, 30}

// RunSeconds are the job lengths of the Cloud Run table.
var RunSeconds = []float64{5, 15, 30, 55}

// CustomExample is a custom shape of the custom table.
type CustomExample struct {
	CPU int
	GB  float64
}

// CustomExamples are the shapes of the custom table. 4 vCPU 48 GB needs
// extended memory in n2, n2d and n4.
var CustomExamples = []CustomExample{{2, 4}, {4, 8}, {4, 32}, {4, 48}}

// Shape is one predefined machine type with its prices in a region.
type Shape struct {
	Region, Type, Family, Arch string
	CPU                        int
	GB                         float64
	OnDemand, Spot             float64 // VM per hour
	DiskType                   string
	DiskHour                   float64 // boot disk (BootDiskGB) per hour
}

// JobCost is the cost of a job of sec seconds: the VM and the boot disk
// for the start time plus the job, at least MinBillSec.
func JobCost(vmHour, diskHour, sec float64) float64 {
	return (vmHour + diskHour) * math.Max(MinBillSec, StartSec+sec) / 3600
}

func familyArch(name string) string {
	if f, ok := machine.Lookup(name); ok {
		return f.Arch
	}
	switch name {
	case "c4a", "t2a", "n4a":
		return "arm64"
	}
	return "x64"
}

func defaultDisk(fam string) string {
	if f, ok := machine.Lookup(fam); ok && f.Hyperdisk {
		return "hyperdisk-balanced"
	}
	return "pd-balanced"
}

// disk returns the price of a boot disk with no provisioned value in USD
// per GiB-hour: the capacity, and for Hyperdisk Balanced the default
// performance above the baseline (machine.HyperdiskDefaultPerfGBHour).
func (b *Book) disk(region, t string) float64 {
	p, ok := b.Disks[region][t]
	if !ok {
		p = b.Disks["us-central1"][t]
	}
	if t == "hyperdisk-balanced" && p > 0 {
		p += machine.HyperdiskDefaultPerfGBHour
	}
	return p
}

// Shapes returns the predefined machine types of the JobVM families in a
// region with the shape name ("standard", "highcpu", "highmem"; "" for
// all). A family without a spot price has Spot 0.
func (b *Book) Shapes(region, shape string) []Shape {
	var out []Shape
	for _, name := range machine.FamilyNames() {
		f, _ := machine.Lookup(name)
		r, ok := b.Families[region][name]
		if !ok {
			continue
		}
		dt := defaultDisk(name)
		for _, cpu := range f.CPUs {
			for sh, ratio := range f.Ratios {
				if shape != "" && sh != shape {
					continue
				}
				// The nominal memory of the type: some types have less
				// than vCPUs x the class ratio (c4d-standard-2 has 7 GiB,
				// not 8; machine.typeMiB). The launcher prices the same.
				typ := fmt.Sprintf("%s-%s-%d", name, sh, cpu)
				gb := machine.RAMGB(typ)
				if gb == 0 {
					gb = float64(cpu) * ratio
				}
				s := Shape{Region: region, Type: typ, Family: name, Arch: f.Arch,
					CPU: cpu, GB: gb, OnDemand: r.CPU*float64(cpu) + r.GB*gb, DiskType: dt,
					DiskHour: BootDiskGB * b.disk(region, dt)}
				if r.SpotCPU > 0 {
					s.Spot = r.SpotCPU*float64(cpu) + r.SpotGB*gb
				}
				out = append(out, s)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CPU != out[j].CPU {
			return out[i].CPU < out[j].CPU
		}
		if out[i].Spot != out[j].Spot {
			return out[i].Spot < out[j].Spot
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// customLimit returns the custom memory range of a family in GB per vCPU.
func customLimit(fam string) (lo, hi float64, ok bool) {
	f, found := machine.Lookup(fam)
	if !found || !f.Custom {
		return 0, 0, false
	}
	return f.CustomGB[0], f.CustomGB[1], true
}

// CustomPrice returns the price per hour of a custom shape, on-demand and
// spot. ok is false when the family has no custom price in the region or
// does not allow the shape.
func (b *Book) CustomPrice(region, fam string, cpu int, gb float64) (od, spot float64, ok bool) {
	lo, hi, okf := customLimit(fam)
	cr, okr := b.Custom[region][fam]
	if !okf || !okr || !machine.CustomCPU(fam, cpu) || gb < lo*float64(cpu) {
		return 0, 0, false
	}
	base, ext := gb, 0.0
	if lim := hi * float64(cpu); gb > lim {
		if cr.ExtGB == 0 {
			return 0, 0, false
		}
		base, ext = lim, gb-lim
	}
	od = cr.CPU*float64(cpu) + cr.GB*base + cr.ExtGB*ext
	if cr.SpotCPU > 0 && cr.SpotGB > 0 && (ext == 0 || cr.SpotExtGB > 0) {
		spot = cr.SpotCPU*float64(cpu) + cr.SpotGB*base + cr.SpotExtGB*ext
	}
	return od, spot, true
}

// CustomRow compares a custom shape with the cheapest predefined shape of
// the same family that has at least the same vCPUs and memory.
type CustomRow struct {
	Family, Type               string
	CPU                        int
	GB                         float64
	OnDemand, Spot             float64
	Predef                     string
	PredefOnDemand, PredefSpot float64
}

// CustomRows returns the custom table of a region.
func (b *Book) CustomRows(region string) []CustomRow {
	all := b.Shapes(region, "")
	var out []CustomRow
	for _, ex := range CustomExamples {
		for _, fam := range machine.FamilyNames() {
			od, spot, ok := b.CustomPrice(region, fam, ex.CPU, ex.GB)
			if !ok {
				continue
			}
			row := CustomRow{Family: fam, Type: fmt.Sprintf("%s-custom-%d-%d", fam, ex.CPU, int(ex.GB*1024)),
				CPU: ex.CPU, GB: ex.GB, OnDemand: od, Spot: spot}
			for _, s := range all {
				if s.Family == fam && s.CPU >= ex.CPU && s.GB >= ex.GB &&
					(row.Predef == "" || s.OnDemand < row.PredefOnDemand) {
					row.Predef, row.PredefOnDemand, row.PredefSpot = s.Type, s.OnDemand, s.Spot
				}
			}
			out = append(out, row)
		}
	}
	return out
}

// otherFamily matches the general-purpose and compute families of the
// catalog for the per-vCPU table (not GPU, memory or storage families).
var otherFamily = regexp.MustCompile(`^[cent][0-9][a-z]?$`)

// VCPURow is the price of one vCPU with 4 GiB of memory per hour.
type VCPURow struct {
	Family, Arch   string
	JobVM          bool
	OnDemand, Spot float64
}

// VCPURows returns the per-vCPU table of a region, the cheapest spot
// price first (on-demand when there is no spot price).
func (b *Book) VCPURows(region string) []VCPURow {
	var out []VCPURow
	for fam, r := range b.Families[region] {
		_, jobvm := machine.Lookup(fam)
		if !jobvm && !otherFamily.MatchString(fam) {
			continue
		}
		row := VCPURow{Family: fam, Arch: familyArch(fam), JobVM: jobvm, OnDemand: r.CPU + 4*r.GB}
		if r.SpotCPU > 0 {
			row.Spot = r.SpotCPU + 4*r.SpotGB
		}
		out = append(out, row)
	}
	key := func(r VCPURow) float64 { return cmp.Or(r.Spot, r.OnDemand) }
	sort.Slice(out, func(i, j int) bool {
		if key(out[i]) != key(out[j]) {
			return key(out[i]) < key(out[j])
		}
		return out[i].Family < out[j].Family
	})
	return out
}

// RunJob is the Cloud Run cost of one job of Sec seconds, after the free
// tier, and the cost of the cheapest VMs. RequestHalf is the request-based
// cost of the 0.5 vCPU, 1 GiB shape (gen1); the other Cloud Run columns
// use RunCPU and RunGiB.
type RunJob struct {
	Sec                      float64
	Request, RequestHalf     float64
	Instance, Job            float64
	DelayedJob               float64
	SpotVM, OnDemandVM       float64
	SpotVMType, OnDemandType string
}

// cheapestVM returns the cheapest predefined shape with at least RunCPU
// vCPUs and RunGiB GB, with the boot disk, spot or on-demand.
func (b *Book) cheapestVM(region string, spot bool) (Shape, float64) {
	var best Shape
	bestP := 0.0
	for _, s := range b.Shapes(region, "") {
		if s.CPU < RunCPU || s.GB < RunGiB {
			continue
		}
		p := s.OnDemand
		if spot {
			if s.Spot == 0 {
				continue
			}
			p = s.Spot
		}
		p += s.DiskHour
		if bestP == 0 || p < bestP {
			best, bestP = s, p
		}
	}
	return best, bestP
}

// runRequestCost is the request-based cost of one job on cpu vCPU and gb
// GiB, with one request after the free requests.
func (b *Book) runRequestCost(rr RunRate, cpu, gb, sec float64) float64 {
	if rr.RequestCPU == 0 {
		return 0
	}
	return RunRequestBilledSec(sec)*(cpu*rr.RequestCPU+gb*rr.RequestGB) + b.RunRequest
}

// RunJobs returns the Cloud Run table of a region. ok is false when the
// region has no Cloud Run prices.
func (b *Book) RunJobs(region string, secs []float64) (rows []RunJob, ok bool) {
	rr, ok := b.Run[region]
	if !ok || rr.JobCPU == 0 {
		return nil, false
	}
	sv, sp := b.cheapestVM(region, true)
	ov, op := b.cheapestVM(region, false)
	for _, s := range secs {
		row := RunJob{Sec: s,
			Request:     b.runRequestCost(rr, RunCPU, RunGiB, s),
			RequestHalf: b.runRequestCost(rr, RunHalfCPU, RunHalfGiB, s),
			Instance:    RunInstanceBilledSec(s) * (RunCPU*rr.InstanceCPU + RunGiB*rr.InstanceGB),
			Job:         RunJobBilledSec(s) * (RunCPU*rr.JobCPU + RunGiB*rr.JobGB),
			DelayedJob:  RunJobBilledSec(s) * (RunCPU*rr.DelayedJobCPU + RunGiB*rr.DelayedJobGB),
			SpotVM:      JobCost(sp, 0, s), OnDemandVM: JobCost(op, 0, s),
			SpotVMType: sv.Type, OnDemandType: ov.Type}
		rows = append(rows, row)
	}
	return rows, true
}

// breakEven returns the longest job length in whole seconds (1 to 3600)
// for which run(s) costs less than the cheapest spot VM, or 0 when it is
// never less.
func (b *Book) breakEven(region string, run func(sec float64) float64) float64 {
	_, sp := b.cheapestVM(region, true)
	if sp == 0 {
		return 0
	}
	last := 0.0
	for s := 1.0; s <= 3600; s++ {
		if c := run(s); c > 0 && c < JobCost(sp, 0, s) {
			last = s
		}
	}
	return last
}

// usd prints a price with at least 3 significant digits and no exponent.
func usd(v float64) string {
	if v == 0 {
		return "-"
	}
	d := 2
	if v < 1 {
		d = 2 - int(math.Floor(math.Log10(v)))
	}
	return fmt.Sprintf("%.*f", d, v)
}

func pct(a, b float64) string {
	if b == 0 {
		return "-"
	}
	return fmt.Sprintf("%+.0f%%", 100*(a-b)/b)
}

func gbText(v float64) string {
	return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", v), "0"), ".")
}

// Advice returns the generated advice sentences for a list of regions.
// The first region is the main region.
func (b *Book) Advice(regions []string) []string {
	if len(regions) == 0 {
		return nil
	}
	main := regions[0]
	var out []string
	add := func(format string, a ...any) { out = append(out, fmt.Sprintf(format, a...)) }

	// 1. The cheapest 4 vCPU shape, spot and on-demand.
	var four []Shape
	for _, s := range b.Shapes(main, "standard") {
		if s.CPU == 4 {
			four = append(four, s)
		}
	}
	if len(four) > 0 {
		cs := four[0]
		co := slices.MinFunc(four, func(x, y Shape) int { return cmpF(x.OnDemand, y.OnDemand) })
		mx := slices.MaxFunc(four, func(x, y Shape) int { return cmpF(x.Spot, y.Spot) })
		add("In %s, the cheapest 4 vCPU standard type on spot is `%s` at %s USD/h (%s USD for a 5 min job). "+
			"The most expensive one on spot is `%s` at %s USD/h.", main, cs.Type, usd(cs.Spot),
			usd(JobCost(cs.Spot, cs.DiskHour, 300)), mx.Type, usd(mx.Spot))
		add("In %s, the cheapest 4 vCPU standard type on-demand is `%s` at %s USD/h.", main, co.Type, usd(co.OnDemand))
	}

	// 2. The spot discount.
	var disc []float64
	for _, s := range b.Shapes(main, "standard") {
		if s.Spot > 0 && s.OnDemand > 0 {
			disc = append(disc, 100*(1-s.Spot/s.OnDemand))
		}
	}
	if len(disc) > 0 {
		sort.Float64s(disc)
		add("In %s, spot costs %.0f%% to %.0f%% less than on-demand for the standard types (median %.0f%%). "+
			"Use spot for jobs that can run again after a preemption.", main, disc[0], disc[len(disc)-1], disc[len(disc)/2])
	}

	// 3. Arm against x64 (JobVM families only).
	var arm, x64 *VCPURow
	for _, r := range b.VCPURows(main) {
		r := r
		if !r.JobVM || r.Spot == 0 {
			continue
		}
		if r.Arch == "arm64" && arm == nil {
			arm = &r
		}
		if r.Arch == "x64" && x64 == nil {
			x64 = &r
		}
	}
	if arm != nil && x64 != nil {
		word := "less"
		if arm.Spot > x64.Spot {
			word = "more"
		}
		add("In %s, the cheapest Arm family on spot is %s at %s USD per vCPU-hour (with 4 GiB). The cheapest x64 family "+
			"on spot is %s at %s USD. Arm costs %.0f%% %s.", main, arm.Family, usd(arm.Spot), x64.Family, usd(x64.Spot),
			math.Abs(100*(arm.Spot-x64.Spot)/x64.Spot), word)
	}

	// 4. Custom shapes.
	for _, r := range b.CustomRows(main) {
		if r.Family != "n2d" || r.CPU != 4 || r.GB != 8 || r.Spot == 0 || r.PredefSpot == 0 {
			continue
		}
		cr := b.Custom[main]["n2d"]
		fr := b.Families[main]["n2d"]
		add("A custom n2d vCPU costs %.1f%% more than a predefined n2d vCPU in %s (on-demand). A custom `%s` "+
			"costs %s USD/h on spot, and `%s` costs %s USD/h: the custom shape changes the price by %s. "+
			"Use a custom shape only when a job needs less memory than the standard type.",
			100*(cr.CPU-fr.CPU)/fr.CPU, main, r.Type, usd(r.Spot), r.Predef, usd(r.PredefSpot), pct(r.Spot, r.PredefSpot))
	}

	// 5. Short jobs: Cloud Run against a VM.
	if rows, ok := b.RunJobs(main, []float64{5}); ok {
		rr := b.Run[main]
		r5 := rows[0]
		add("A job of 5 s on the cheapest spot VM (`%s`, %d s start, 1 min minimum, %d GB boot disk) costs %s USD. "+
			"On Cloud Run (with the measured runner overhead) it costs %s USD request-based with 1 vCPU and 2 GiB, %s USD "+
			"request-based with 0.5 vCPU and 1 GiB (gen1), and %s USD as a Cloud Run job (1 minute minimum). All after the free tier.",
			r5.SpotVMType, StartSec, BootDiskGB, usd(r5.SpotVM), usd(r5.Request), usd(r5.RequestHalf), usd(r5.Job))
		be := func(cpu, gb float64) string {
			v := b.breakEven(main, func(s float64) float64 { return b.runRequestCost(rr, cpu, gb, s) })
			if v == 0 {
				return "never"
			}
			return fmt.Sprintf("up to %.0f s", v)
		}
		jobBE := b.breakEven(main, func(s float64) float64 { return RunJobBilledSec(s) * (RunCPU*rr.JobCPU + RunGiB*rr.JobGB) })
		jobText := "Cloud Run Jobs never cost less than this VM: they bill at least 1 minute, and their price per second is higher."
		if jobBE > 0 {
			jobText = fmt.Sprintf("Cloud Run Jobs cost less up to %.0f s.", jobBE)
		}
		add("In %s, Cloud Run request-based billing costs less than the cheapest spot VM for jobs %s (1 vCPU, 2 GiB) "+
			"and %s (0.5 vCPU, 1 GiB, gen1). For longer jobs, the spot VM costs less. %s",
			main, be(RunCPU, RunGiB), be(RunHalfCPU, RunHalfGiB), jobText)
	}

	// 6. Regions.
	if len(regions) > 1 {
		type rp struct {
			r string
			p float64
		}
		var list []rp
		for _, r := range regions {
			if v, ok := b.Families[r]["n2d"]; ok && v.SpotCPU > 0 {
				list = append(list, rp{r, 4*v.SpotCPU + 16*v.SpotGB})
			}
		}
		if len(list) > 1 {
			sort.Slice(list, func(i, j int) bool { return list[i].p < list[j].p })
			lo, hi := list[0], list[len(list)-1]
			add("In this list, `n2d-standard-4` on spot is cheapest in %s (%s USD/h) and most expensive in %s (%s USD/h, %s).",
				lo.r, usd(lo.p), hi.r, usd(hi.p), pct(hi.p, lo.p))
		}
	}

	// 7. Local SSD.
	gen := b.LocalSSD[main][""]
	if c4, ok := b.LocalSSD[main]["c4"]; ok && gen.OnDemand > 0 {
		add("Local SSD in %s: the general SKU (n1, n2, n2d, c3, c3d) costs %s USD per GiB-month, the c4 SKU costs %s USD "+
			"per GiB-month. A spot VM pays %s and %s USD.", main, usd(gen.OnDemand*HoursPerMonth),
			usd(c4.OnDemand*HoursPerMonth), usd(gen.Spot*HoursPerMonth), usd(c4.Spot*HoursPerMonth))
	}

	// 8. Windows.
	if b.WindowsVCPUHour > 0 {
		for _, s := range b.Shapes(main, "standard") {
			if s.Type == "n2d-standard-4" && s.Spot > 0 {
				add("The Windows Server license adds %s USD per vCPU-hour, also on spot. For `n2d-standard-4` on spot "+
					"in %s, the license (%s USD/h) is %.1f times the VM price (%s USD/h).", usd(b.WindowsVCPUHour), main,
					usd(4*b.WindowsVCPUHour), 4*b.WindowsVCPUHour/s.Spot, usd(s.Spot))
			}
		}
	}
	return out
}

func cmpF(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
