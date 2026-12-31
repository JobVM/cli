// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package carbon makes the carbon estimate of a job (docs/optimize.md,
// "Carbon estimate"; T21 of a study).
//
// The estimate is a model, not a measurement. It uses the method of Cloud
// Carbon Footprint (CCF, https://www.cloudcarbonfootprint.org/docs/methodology/):
//
//	watts per vCPU = min + use x (max - min)
//	IT Wh          = hours x (vCPUs x watts per vCPU + GB x 0.392 + GPUs x GPU watts)
//	Wh             = IT Wh x PUE
//	g CO2e         = Wh / 1000 x grid intensity of the region (g CO2e/kWh)
//
// The min and max watts of each CPU microarchitecture, the GPU watts, the
// memory watts and the PUE values are the GCP constants of CCF at commit
// 2b4485d0397895bba02e723038f6d8f005f9bcd3 (2026-03-18), file
// packages/gcp/src/domain/GcpFootprintEstimationConstants.ts. The grid
// intensity is the location-based value of Google for each region
// (regions_data.go, controller/cmd/gencarbon). It is not market-based:
// the carbon-free energy that Google buys is not subtracted. The CFE
// share of the region is a separate fact.
package carbon

import (
	"math"
	"strings"
	"time"
)

// Method names the model in each event (details.carbon.method). A change
// of a coefficient or of the formula gets a new name.
const Method = "ccf-2026-03"

// Grid is the carbon data of one region.
type Grid struct {
	GCO2eKWh float64 // location-based grid intensity, g CO2e per kWh
	CFEPct   float64 // the hourly carbon-free energy share of Google, percent
}

// GridOf returns the grid data of a region.
func GridOf(region string) (Grid, bool) {
	g, ok := grid[region]
	return g, ok
}

// RegionOf returns the region of a zone ("us-central1-a" gives
// "us-central1"); "" when the value is not a zone.
func RegionOf(zone string) string {
	i := strings.LastIndexByte(zone, '-')
	if i <= 0 {
		return ""
	}
	return zone[:i]
}

// Coeff is the min and max power of one vCPU or one GPU, in watts.
type Coeff struct {
	Name       string
	MinW, MaxW float64
}

// The CPU coefficients of CCF (watts per vCPU at 0 % and 100 % use). The
// GCP file of CCF has no row for AMD EPYC 2nd Gen (Rome); its value is
// from the AWS file of the same CCF commit
// (packages/aws/src/domain/AwsFootprintEstimationConstants.ts).
var cpus = map[string]Coeff{
	"sandy_bridge":     {"sandy_bridge", 2.21, 8.6},
	"ivy_bridge":       {"ivy_bridge", 1.71, 5.51},
	"haswell":          {"haswell", 1.86, 5.56},
	"broadwell":        {"broadwell", 0.71, 3.39},
	"skylake":          {"skylake", 0.61, 3.87},
	"cascade_lake":     {"cascade_lake", 0.69, 3.75},
	"icelake":          {"icelake", 0.77, 3.65},
	"sapphire_rapids":  {"sapphire_rapids", 1.04, 4.06},
	"emerald_rapids":   {"emerald_rapids", 0.81, 4.38},
	"granite_rapids":   {"granite_rapids", 0.58, 2.37},
	"amd_epyc_2nd_gen": {"amd_epyc_2nd_gen", 0.47, 1.69},
	"amd_epyc_3rd_gen": {"amd_epyc_3rd_gen", 0.46, 1.83},
	"amd_epyc_4th_gen": {"amd_epyc_4th_gen", 0.74, 2.2},
	"amd_epyc_5th_gen": {"amd_epyc_5th_gen", 0.27, 1.36},
}

// MedianCPU is the CCF median of the GCP microarchitectures. CCF uses it
// for a CPU without a coefficient (Google Axion, Ampere Altra, E2).
var MedianCPU = Coeff{"median", 0.68, 4.11}

// platforms maps a part of the GCE cpuPlatform text to a CPU coefficient.
var platforms = []struct{ text, cpu string }{
	{"sandy bridge", "sandy_bridge"}, {"ivy bridge", "ivy_bridge"}, {"haswell", "haswell"},
	{"broadwell", "broadwell"}, {"skylake", "skylake"}, {"cascade lake", "cascade_lake"},
	{"ice lake", "icelake"}, {"sapphire rapids", "sapphire_rapids"}, {"emerald rapids", "emerald_rapids"},
	{"granite rapids", "granite_rapids"}, {"rome", "amd_epyc_2nd_gen"}, {"milan", "amd_epyc_3rd_gen"},
	{"genoa", "amd_epyc_4th_gen"}, {"turin", "amd_epyc_5th_gen"},
}

// families maps a machine family to a CPU coefficient when the platform
// of the VM is not known. The rows n2, t2d, c2d, c2, c3, h3, c4, n4, m3,
// g2 and a3 are the mapping of CCF (packages/gcp/src/lib/MachineTypes.ts).
// The rows n2d, c3d, c4d and n4d are from the Compute Engine page
// https://docs.cloud.google.com/compute/docs/cpu-platforms (read
// 2026-11-26): N2D is AMD Milan (CCF: Rome), C3D is AMD Genoa, C4D and
// N4D are AMD Turin (not in CCF).
var families = map[string]string{
	"n2": "cascade_lake", "n2d": "amd_epyc_3rd_gen", "t2d": "amd_epyc_3rd_gen", "c2d": "amd_epyc_3rd_gen",
	"c2": "cascade_lake", "c3": "sapphire_rapids", "h3": "sapphire_rapids", "c4": "emerald_rapids",
	"n4": "emerald_rapids", "m3": "icelake", "g2": "cascade_lake", "a3": "emerald_rapids",
	"c3d": "amd_epyc_4th_gen", "c4d": "amd_epyc_5th_gen", "n4d": "amd_epyc_5th_gen",
}

func cpuCoeff(platform, machineType string) Coeff {
	p := strings.ToLower(platform)
	for _, m := range platforms {
		if p != "" && strings.Contains(p, m.text) {
			return cpus[m.cpu]
		}
	}
	fam, _, _ := strings.Cut(strings.ToLower(machineType), "-")
	if c, ok := families[fam]; ok {
		return cpus[c]
	}
	return MedianCPU
}

// gpus are the GPU coefficients of CCF (watts at 0 % and 100 % use), by
// the gpu= kind of the labels.
var gpus = map[string]Coeff{
	"t4":        {"nvidia_t4", 8.4, 71.4},
	"l4":        {"nvidia_l4", 8.64, 73.44},
	"a100":      {"nvidia_a100", 48, 408},
	"a100-80gb": {"nvidia_a100", 48, 408},
	"h100":      {"nvidia_h100", 84, 714},
}

// MemWattsPerGB is the CCF memory coefficient (0.000392 kWh per GB-hour).
const MemWattsPerGB = 0.392

// DefaultPUE is the CCF average PUE of Google. pues are the CCF values of
// the regions with a published trailing twelve-month PUE.
const DefaultPUE = 1.1

var pues = map[string]float64{
	"us-east4": 1.08, "us-central1": 1.11, "us-central2": 1.11, "europe-west1": 1.09,
	"europe-west4": 1.07, "europe-north1": 1.09, "asia-east1": 1.12, "asia-southeast1": 1.13,
}

// PUE returns the PUE of a region.
func PUE(region string) float64 {
	if p, ok := pues[region]; ok {
		return p
	}
	return DefaultPUE
}

// DefaultUtil is the CCF average use of hyperscale servers (50 %). The
// estimate uses it when the job has no measured use.
const DefaultUtil = 0.5

// The sources of the use value.
const (
	UtilMeasured = "measured" // the CPU use that the agent measured
	UtilDefault  = "default"  // DefaultUtil
)

// Input is what the estimate needs. A use value below 0 is not known.
type Input struct {
	Region      string
	MachineType string
	CPUPlatform string
	VCPUs       float64
	MemGB       float64
	Duration    time.Duration
	CPUUtil     float64 // 0 to 1
	GPUKind     string
	GPUs        int
	GPUUtil     float64 // 0 to 1
}

// Estimate is the result. The Wh values without "IT" include the PUE.
type Estimate struct {
	Region   string
	Wh       float64 // the energy of the job with the PUE
	CPUWh    float64 // IT energy of the vCPUs
	MemWh    float64 // IT energy of the memory
	GPUWh    float64 // IT energy of the GPUs
	PUE      float64
	CO2eG    float64 // location-based
	GridG    float64 // g CO2e per kWh
	GridYear int
	CFEPct   float64
	CPU      string // the CPU coefficient name
	UtilPct  float64
	Util     string // UtilMeasured or UtilDefault
}

// ITWh is the energy without the PUE.
func (e Estimate) ITWh() float64 { return e.CPUWh + e.MemWh + e.GPUWh }

func isFinite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// Compute makes the estimate. ok is false when the region is not in the
// grid table, or the job has no time or no vCPUs.
func Compute(in Input) (Estimate, bool) {
	g, ok := grid[in.Region]
	if !ok || !isFinite(in.VCPUs) || in.VCPUs <= 0 || in.Duration <= 0 {
		return Estimate{}, false
	}
	h := in.Duration.Hours()
	c := cpuCoeff(in.CPUPlatform, in.MachineType)
	u, src := in.CPUUtil, UtilMeasured
	if !isFinite(u) || u < 0 {
		u, src = DefaultUtil, UtilDefault
	}
	u = math.Min(u, 1)
	memGB := in.MemGB
	if !isFinite(memGB) || memGB < 0 {
		memGB = 0
	}
	e := Estimate{Region: in.Region, PUE: PUE(in.Region), GridG: g.GCO2eKWh, GridYear: GridYear, CFEPct: g.CFEPct,
		CPU: c.Name, UtilPct: u * 100, Util: src}
	e.CPUWh = h * in.VCPUs * (c.MinW + u*(c.MaxW-c.MinW))
	e.MemWh = h * memGB * MemWattsPerGB
	if gc, ok := gpus[in.GPUKind]; ok && in.GPUs > 0 {
		gu := in.GPUUtil
		if !isFinite(gu) || gu < 0 {
			gu = DefaultUtil
		}
		gu = math.Min(gu, 1)
		e.GPUWh = h * float64(in.GPUs) * (gc.MinW + gu*(gc.MaxW-gc.MinW))
	}
	e.Wh = e.ITWh() * e.PUE
	e.CO2eG = e.Wh / 1000 * e.GridG
	return e, true
}

// CO2eAt is the location-based CO2e of the same IT energy in another
// region, in g. ok is false when the region is not in the grid table.
func CO2eAt(itWh float64, region string) (float64, bool) {
	g, ok := grid[region]
	if !ok {
		return 0, false
	}
	return itWh * PUE(region) / 1000 * g.GCO2eKWh, true
}

func round(v float64, digits int) float64 {
	p := math.Pow(10, float64(digits))
	return math.Round(v*p) / p
}

// Details is the object details.carbon of job.timeline.
func (e Estimate) Details() map[string]any {
	d := map[string]any{
		"method": Method, "estimate": true, "region": e.Region,
		"wh": round(e.Wh, 3), "co2e_g": round(e.CO2eG, 3), "it_wh": round(e.ITWh(), 3),
		"cpu_wh": round(e.CPUWh, 3), "mem_wh": round(e.MemWh, 3),
		"grid_g_kwh": e.GridG, "grid_year": e.GridYear, "cfe_pct": e.CFEPct, "pue": e.PUE,
		"cpu": e.CPU, "util_pct": round(e.UtilPct, 1), "util": e.Util,
	}
	if e.GPUWh > 0 {
		d["gpu_wh"] = round(e.GPUWh, 3)
	}
	return d
}
