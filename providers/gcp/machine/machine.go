// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package machine converts a label spec into Compute Engine machine types.
// It is the Sizer of the GCP provider: provider data, not core logic.
//
// Candidates returns all machine types that match the spec, the cheapest
// first. The launcher tries them in this order when a type has no capacity.
//
// Family fallback: a job that names no machine (no type=, family= or gpu=,
// and no nested-virt) gets candidates from a list of default families, not
// from one family. When one family has no quota or no capacity, the
// launcher tries the next one. See the design notes,
// section "Family fallback".
package machine

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/jobvm/cli/internal/familyspeed"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/provider"
)

// LocalSSD modes of a family.
const (
	SSDNone   = ""       // no local SSD
	SSDAttach = "attach" // attach 375 GB SCRATCH NVMe disks to the VM (n1, n2, n2d)
	SSDBundle = "lssd"   // use the "-lssd" machine type, which has the disks built in
)

// LocalSSDGB is the size of one local SSD disk or partition.
const LocalSSDGB = 375

// Family describes one Compute Engine machine family.
type Family struct {
	Name       string
	Arch       string             // "x64" or "arm64"
	Ratios     map[string]float64 // shape name -> GB per vCPU
	CPUs       []int              // vCPU counts of the predefined shapes
	Custom     bool               // supports custom machine types
	CustomGB   [2]float64         // custom memory range in GB per vCPU
	Hyperdisk  bool               // supports only Hyperdisk boot disks
	Spot       bool               // supports spot provisioning
	NestedVirt bool               // supports nested virtualization (Intel CPUs)
	LocalSSD   string             // SSDNone, SSDAttach or SSDBundle
	Usable     float64            // guest memory (MemTotal) / nominal memory; 0: DefaultUsable
	// ThreadsPerCore is the number of threads of one CPU core in the
	// predefined types (smt.go): 2 (SMT: smt=off takes the type with 2 ×
	// cpu vCPUs and sets threadsPerCore = 1), 1 (each vCPU is a core:
	// smt=off changes nothing), 0 (JobVM refuses smt=off).
	ThreadsPerCore int
}

// Ratios is the shape class: "standard" is the 4 GB per vCPU class. The
// nominal memory of some types is less than the class (c4d-standard-2 has
// 7 GiB, not 8): see typeMiB. A job without a ram key matches the class.
var std3 = map[string]float64{"highcpu": 2, "standard": 4, "highmem": 8}
var std3n2 = map[string]float64{"highcpu": 1, "standard": 4, "highmem": 8}

// Usable is the lowest measured MemTotal / nominal memory of the family:
// the guest kernel and the firmware keep a part of the memory. Source:
// job.usage mem_total_mb (dev, 2026-11-25 to 2026-11-28) and the e2e
// check-vm.sh MemTotal lines; see a study,
// section "Usable memory". The smallest shape has the lowest ratio (2 vCPU:
// 96.6 % to 96.9 %; 16 vCPU: 98.1 %). n4 and c4: 4 vCPU measured (97.5 %),
// the value is the lowest 2 vCPU value of the other families. e2 and n1:
// not measured (DefaultUsable).
var families = map[string]Family{
	"e2": {Name: "e2", Arch: "x64", Ratios: std3n2,
		CPUs: []int{2, 4, 8, 16, 32}, Custom: true, CustomGB: [2]float64{0.5, 8}, Spot: true},
	"n1": {Name: "n1", Arch: "x64", Ratios: map[string]float64{"highcpu": 0.9, "standard": 3.75, "highmem": 6.5},
		CPUs: []int{1, 2, 4, 8, 16, 32, 64, 96}, Spot: true, NestedVirt: true, LocalSSD: SSDAttach, ThreadsPerCore: 2},
	"n2": {Name: "n2", Arch: "x64", Ratios: std3n2,
		CPUs: []int{2, 4, 8, 16, 32, 48, 64, 80, 96, 128}, Custom: true, CustomGB: [2]float64{0.5, 8}, Spot: true,
		NestedVirt: true, LocalSSD: SSDAttach, Usable: 0.968, ThreadsPerCore: 2},
	"n2d": {Name: "n2d", Arch: "x64", Ratios: std3n2,
		CPUs: []int{2, 4, 8, 16, 32, 48, 64, 80, 96, 128, 224}, Custom: true, CustomGB: [2]float64{0.5, 8}, Spot: true,
		LocalSSD: SSDAttach, Usable: 0.968, ThreadsPerCore: 2},
	"t2d": {Name: "t2d", Arch: "x64", Ratios: map[string]float64{"standard": 4},
		CPUs: []int{1, 2, 4, 8, 16, 32, 48, 60}, Spot: true, Usable: 0.968, ThreadsPerCore: 1},
	"c3": {Name: "c3", Arch: "x64", Ratios: std3,
		CPUs: []int{4, 8, 22, 44, 88, 176}, Spot: true, NestedVirt: true, LocalSSD: SSDBundle, Usable: 0.975, ThreadsPerCore: 2},
	"c3d": {Name: "c3d", Arch: "x64", Ratios: std3,
		CPUs: []int{4, 8, 16, 30, 60, 90, 180, 360}, Spot: true, LocalSSD: SSDBundle, Usable: 0.975, ThreadsPerCore: 2},
	"n4": {Name: "n4", Arch: "x64", Ratios: std3,
		CPUs: []int{2, 4, 8, 16, 32, 48, 64, 80}, Custom: true, CustomGB: [2]float64{2, 8}, Hyperdisk: true, Spot: true,
		NestedVirt: true, Usable: 0.965, ThreadsPerCore: 2},
	"c4": {Name: "c4", Arch: "x64", Ratios: std3,
		CPUs: []int{2, 4, 8, 16, 24, 32, 48, 96, 144, 192, 288}, Hyperdisk: true, Spot: true, NestedVirt: true,
		LocalSSD: SSDBundle, Usable: 0.965, ThreadsPerCore: 2},
	"c4d": {Name: "c4d", Arch: "x64", Ratios: std3,
		CPUs: []int{2, 4, 8, 16, 32, 48, 64, 96, 192, 384}, Hyperdisk: true, Spot: true, LocalSSD: SSDBundle,
		Usable: 0.966, ThreadsPerCore: 2},
	"t2a": {Name: "t2a", Arch: "arm64", Ratios: map[string]float64{"standard": 4},
		CPUs: []int{1, 2, 4, 8, 16, 32, 48}, Spot: true, Usable: 0.965, ThreadsPerCore: 1},
	"c4a": {Name: "c4a", Arch: "arm64", Ratios: std3,
		CPUs: []int{1, 2, 4, 8, 16, 32, 48, 64, 72}, Hyperdisk: true, Spot: true, LocalSSD: SSDBundle,
		Usable: 0.965, ThreadsPerCore: 1},
	// n4d: not in the default family lists. A job selects it with
	// family=n4d. n4a: the first family of DefaultFamiliesArm64 (operator
	// decision 2026-11-28). The shapes are from
	// "gcloud compute machine-types list" in us-central1-a (2026-11-28)
	// and the Compute Engine page "General-purpose machine family"
	// (read 2026-11-28): highcpu 2, standard 4 and highmem 8 GB per vCPU,
	// the same vCPU counts for each shape. Both families support only
	// Hyperdisk (no Persistent Disk, no local SSD) and support Spot VMs.
	// Compute Engine has custom n4d and n4a types; JobVM does not use
	// them yet (the custom vCPU and memory limits are not in customCPU).
	//
	// n4d: AMD EPYC 5th generation (Turin), the same CPU as c4d.
	"n4d": {Name: "n4d", Arch: "x64", Ratios: std3,
		CPUs: []int{2, 4, 8, 16, 32, 48, 64, 80, 96}, Hyperdisk: true, Spot: true,
		Usable: DefaultUsable, ThreadsPerCore: 2}, // usable ratio inferred, not measured
	// n4a: Google Axion (Arm Neoverse N3), the same CPU maker as c4a.
	"n4a": {Name: "n4a", Arch: "arm64", Ratios: std3,
		CPUs: []int{1, 2, 4, 8, 16, 32, 48, 64}, Hyperdisk: true, Spot: true,
		Usable: DefaultUsable, ThreadsPerCore: 1}, // usable ratio inferred, not measured: no n4a MemTotal in the docs yet
}

// DefaultUsable is the usable memory ratio of a family without a
// measurement (e2, n1). It is the lowest measured value of a 2 vCPU
// shape (c4a, t2a: 96.5 %). It is inferred, not measured, for these
// families.
const DefaultUsable = 0.965

// RAMFloor: a job with a ram=N key (or a preset with ram) needs a usable
// memory of at least RAMFloor × N GiB. This is the guest memory of a full
// N GiB VM on each measured family (MemTotal 96.5 % or more), so
// n2d-standard-2 (8 GiB) is enough for ram=8. c4d-standard-2 (7 GiB,
// usable 6.8 GiB) is not.
const RAMFloor = 0.96

// typeMiB is the nominal memory in MiB of the predefined types whose
// memory is not vCPUs × the class ratio. Source: "gcloud compute
// machine-types list" (field memoryMb) in us-central1-a, 2026-11-28. An
// "-lssd" type has the memory of the type without "-lssd".
var typeMiB = map[string]int{
	"c3d-highcpu-30": 60416, "c3d-highcpu-60": 120832, "c3d-highcpu-90": 181248, "c3d-highcpu-180": 362496,
	"c3d-highcpu-360": 724992, "c4-highmem-2": 15360, "c4-highmem-4": 31744, "c4-highmem-8": 63488,
	"c4-highmem-16": 126976, "c4-highmem-24": 190464, "c4-highmem-32": 253952, "c4-highmem-48": 380928,
	"c4-highmem-96": 761856, "c4-highmem-144": 1142784, "c4-highmem-192": 1523712, "c4-highmem-288": 2285568,
	"c4-standard-2": 7168, "c4-standard-4": 15360, "c4-standard-8": 30720, "c4-standard-16": 61440,
	"c4-standard-24": 92160, "c4-standard-32": 122880, "c4-standard-48": 184320, "c4-standard-96": 368640,
	"c4-standard-144": 552960, "c4-standard-192": 737280, "c4-standard-288": 1105920, "c4d-highcpu-2": 3072,
	"c4d-highcpu-4": 7168, "c4d-highcpu-8": 15360, "c4d-highcpu-16": 30720, "c4d-highcpu-32": 61440,
	"c4d-highcpu-48": 92160, "c4d-highcpu-64": 122880, "c4d-highcpu-96": 184320, "c4d-highcpu-192": 368640,
	"c4d-highcpu-384": 737280, "c4d-highmem-2": 15360, "c4d-highmem-4": 31744, "c4d-highmem-8": 64512,
	"c4d-highmem-16": 129024, "c4d-highmem-32": 258048, "c4d-highmem-48": 387072, "c4d-highmem-64": 516096,
	"c4d-highmem-96": 774144, "c4d-highmem-192": 1548288, "c4d-highmem-384": 3096576, "c4d-standard-2": 7168,
	"c4d-standard-4": 15360, "c4d-standard-8": 31744, "c4d-standard-16": 63488, "c4d-standard-32": 126976,
	"c4d-standard-48": 190464, "c4d-standard-64": 253952, "c4d-standard-96": 380928, "c4d-standard-192": 761856,
	"c4d-standard-384": 1523712, "n2-highmem-128": 884736,
}

// nominalGB returns the memory in GiB of the predefined type FAMILY-SHAPE-CPU.
func nominalGB(f Family, shape string, cpu int) float64 {
	if mb, ok := typeMiB[fmt.Sprintf("%s-%s-%d", f.Name, shape, cpu)]; ok {
		return float64(mb) / 1024
	}
	return float64(cpu) * f.Ratios[shape]
}

// usable returns the usable memory ratio of the family.
func (f Family) usable() float64 { return cmp.Or(f.Usable, DefaultUsable) }

// UsableRatio returns the usable memory ratio (MemTotal / nominal) of a
// family. An unknown family gets DefaultUsable.
func UsableRatio(family string) float64 { return families[family].usable() }

// UsableGB returns the usable memory in GiB of a machine type: the
// nominal memory × the usable ratio of the family. It returns 0 when the
// name does not tell the memory.
func UsableGB(machineType string) float64 {
	return RAMGB(machineType) * UsableRatio(FamilyOf(machineType))
}

// fitsRAM tells if a shape with the nominal memory gb (and the class
// memory class: vCPUs × the class ratio) matches the memory of the spec.
// Without a ram key, the class must be 4 GB per vCPU (as before the usable
// memory rule). With a ram key, the usable memory must be at least
// RAMFloor × the low end, and the nominal memory at most the high end.
func fitsRAM(s labels.Spec, f Family, cpu int, class, gb float64) bool {
	lo, hi := s.RAMRange(cpu)
	if s.RAMGB == 0 {
		return class == float64(lo)
	}
	return gb*f.usable() >= float64(lo)*RAMFloor-1e-9 && (hi < 0 || gb <= float64(hi))
}

// customGB returns the smallest custom memory in GiB (a multiple of 256
// MiB) for the low end lo of the spec: not less than lo, and with a ram
// key enough for the usable memory rule.
func customGB(s labels.Spec, f Family, lo int) float64 {
	gb := float64(lo)
	if s.RAMGB > 0 {
		gb = max(gb, math.Ceil(float64(lo)*RAMFloor/f.usable()*4)/4)
	}
	return gb
}

// lssdParts is the number of built-in local SSD partitions of each "-lssd"
// machine type. Source: "gcloud compute machine-types list" in us-central1-a,
// 2026-11-21 (field bundledLocalSsds.partitionCount).
var lssdParts = map[string]int{
	"c3-standard-4-lssd": 1, "c3-standard-8-lssd": 2, "c3-standard-22-lssd": 4, "c3-standard-44-lssd": 8,
	"c3-standard-88-lssd": 16, "c3-standard-176-lssd": 32,
	"c3d-standard-8-lssd": 1, "c3d-standard-16-lssd": 1, "c3d-standard-30-lssd": 2, "c3d-standard-60-lssd": 4,
	"c3d-standard-90-lssd": 8, "c3d-standard-180-lssd": 16, "c3d-standard-360-lssd": 32,
	"c3d-highmem-8-lssd": 1, "c3d-highmem-16-lssd": 1, "c3d-highmem-30-lssd": 2, "c3d-highmem-60-lssd": 4,
	"c3d-highmem-90-lssd": 8, "c3d-highmem-180-lssd": 16, "c3d-highmem-360-lssd": 32,
	"c4-standard-4-lssd": 1, "c4-standard-8-lssd": 1, "c4-standard-16-lssd": 2, "c4-standard-24-lssd": 4,
	"c4-standard-32-lssd": 5, "c4-standard-48-lssd": 8, "c4-standard-96-lssd": 16, "c4-standard-144-lssd": 24,
	"c4-standard-192-lssd": 32, "c4-standard-288-lssd": 48,
	"c4-highmem-4-lssd": 1, "c4-highmem-8-lssd": 1, "c4-highmem-16-lssd": 2, "c4-highmem-24-lssd": 4,
	"c4-highmem-32-lssd": 5, "c4-highmem-48-lssd": 8, "c4-highmem-96-lssd": 16, "c4-highmem-144-lssd": 24,
	"c4-highmem-192-lssd": 32, "c4-highmem-288-lssd": 48,
	"c4a-standard-4-lssd": 1, "c4a-standard-8-lssd": 2, "c4a-standard-16-lssd": 4, "c4a-standard-32-lssd": 6,
	"c4a-standard-48-lssd": 10, "c4a-standard-64-lssd": 14, "c4a-standard-72-lssd": 16,
	"c4a-highmem-4-lssd": 1, "c4a-highmem-8-lssd": 2, "c4a-highmem-16-lssd": 4, "c4a-highmem-32-lssd": 6,
	"c4a-highmem-48-lssd": 10, "c4a-highmem-64-lssd": 14, "c4a-highmem-72-lssd": 16,
	"c4d-standard-8-lssd": 1, "c4d-standard-16-lssd": 1, "c4d-standard-32-lssd": 2, "c4d-standard-48-lssd": 4,
	"c4d-standard-64-lssd": 6, "c4d-standard-96-lssd": 8, "c4d-standard-192-lssd": 16, "c4d-standard-384-lssd": 32,
	"c4d-highmem-8-lssd": 1, "c4d-highmem-16-lssd": 1, "c4d-highmem-32-lssd": 2, "c4d-highmem-48-lssd": 4,
	"c4d-highmem-64-lssd": 6, "c4d-highmem-96-lssd": 8, "c4d-highmem-192-lssd": 16, "c4d-highmem-384-lssd": 32,
}

// gpuShape is one machine type with built-in GPUs.
type gpuShape struct {
	Name string
	CPU  int
	GB   float64
	GPUs int
}

// gpuShapes: GPU kind -> machine types with that GPU built in. Source:
// "gcloud compute machine-types list" in us-central1, 2026-11-21.
var gpuShapes = map[string][]gpuShape{
	"l4": {{"g2-standard-4", 4, 16, 1}, {"g2-standard-8", 8, 32, 1}, {"g2-standard-12", 12, 48, 1},
		{"g2-standard-16", 16, 64, 1}, {"g2-standard-24", 24, 96, 2}, {"g2-standard-32", 32, 128, 1},
		{"g2-standard-48", 48, 192, 4}, {"g2-standard-96", 96, 384, 8}},
	"a100": {{"a2-highgpu-1g", 12, 85, 1}, {"a2-highgpu-2g", 24, 170, 2}, {"a2-highgpu-4g", 48, 340, 4},
		{"a2-highgpu-8g", 96, 680, 8}, {"a2-megagpu-16g", 96, 1360, 16}},
	"a100-80gb": {{"a2-ultragpu-1g", 12, 170, 1}, {"a2-ultragpu-2g", 24, 340, 2}, {"a2-ultragpu-4g", 48, 680, 4},
		{"a2-ultragpu-8g", 96, 1360, 8}},
	"h100": {{"a3-highgpu-1g", 26, 234, 1}, {"a3-highgpu-2g", 52, 468, 2}, {"a3-highgpu-4g", 104, 936, 4},
		{"a3-highgpu-8g", 208, 1872, 8}},
}

// attachGPUs: GPU kinds that attach to an N1 VM, with the accelerator type
// name and the allowed counts.
var attachGPUs = map[string]struct {
	Type   string
	Counts []int
}{
	"t4": {"nvidia-tesla-t4", []int{1, 2, 4}},
}

// MaxCandidates limits the machine types that the launcher tries for one job.
const MaxCandidates = 8

// MaxPerFamily limits the machine types of one family in the candidates.
const MaxPerFamily = 4

// Candidate is one machine type that matches a spec.
type Candidate = provider.Candidate

// The values of Sizer.Fallback (JOBVM_MACHINE_FALLBACK).
const (
	FallbackAuto = "auto" // an unrestricted job uses all default families
	FallbackOff  = "off"  // an unrestricted job uses the first default family that has its shape
)

// DefaultFamiliesX64 and DefaultFamiliesArm64 are the default families of
// an unrestricted job. With FallbackAuto, the candidates are sorted by
// the price per unit of work (WorkPrice), so the list order is not a
// priority. With FallbackOff, the job uses the first family of the list
// that has the shape. All families here support spot, pd-balanced boot
// disks or Hyperdisk, and the 4 GB per vCPU shape.
//
// The order (a study, operator
// decision 2026-11-28): c4d first, because it is the cheapest per unit of
// work at 2 vCPU (the default job) and it has all shapes; c3d has no
// 2 vCPU shape. The sort gives c4d at cpu=2 and c3d at cpu=4 and more.
//
// arm64 (the section "n4a against c4a" of the same doc, n = 10 jobs per
// cell; operator decision 2026-11-28): n4a first. It costs 48 % less per
// Redis build than c4a at 0.96 times the c4a speed. The sort gives n4a
// at cpu=2, 4 and 8. c4a is the first fallback, then t2a.
//
// Not in the x64 list: e2 (the cheapest, but its vCPU platform is not
// fixed and it is slower), n4 and c4 (more expensive per unit of work,
// Hyperdisk only), n1 (old). An install can change the lists.
var (
	DefaultFamiliesX64   = []string{"c4d", "c3d", "n2d", "n2", "t2d", "c3"}
	DefaultFamiliesArm64 = []string{"n4a", "c4a", "t2a"}
)

// WorkPrice is the sort key of a candidate: the price per hour divided
// by the relative speed of the family (internal/familyspeed). It is the
// price of one unit of CPU work. A family without a measured speed gets
// the speed 1.00.
func WorkPrice(c Candidate, spot bool) float64 {
	p := c.Price
	if spot && c.SpotPrice > 0 {
		p = c.SpotPrice
	}
	return p / familyspeed.Of(c.Family)
}

// Sizer implements provider.Sizer with the Compute Engine table. The zero
// value uses FallbackAuto and the built-in default family lists.
type Sizer struct {
	Fallback      string   // FallbackAuto (also empty) or FallbackOff
	FamiliesX64   []string // nil: DefaultFamiliesX64
	FamiliesArm64 []string // nil: DefaultFamiliesArm64
	// FastIOPS and FastMBps are the provisioned IOPS and throughput
	// (MiB/s) of the Hyperdisk Balanced boot disk of disk=fast on a
	// shape without a local SSD (fastdisk.go). 0: DefaultFastIOPS and
	// DefaultFastMBps.
	FastIOPS int
	FastMBps int
	// DefaultIOPS and DefaultMBps are the provisioned IOPS and
	// throughput (MiB/s) of each other Hyperdisk Balanced boot disk
	// (fastdisk.go). Both 0: Google selects them by the disk size.
	DefaultIOPS int
	DefaultMBps int
}

// Candidates implements provider.Sizer.
func (z Sizer) Candidates(s labels.Spec, region string) ([]provider.Candidate, error) {
	return z.candidates(s, region)
}

var _ provider.Sizer = Sizer{}

// ParseFallback reads a JOBVM_MACHINE_FALLBACK value. Empty means auto.
func ParseFallback(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", FallbackAuto, "on", "true":
		return FallbackAuto, nil
	case FallbackOff, "false":
		return FallbackOff, nil
	}
	return "", fmt.Errorf("machine: fallback must be auto or off, got %q", v)
}

// CheckFamilies checks a default family list for an architecture.
func CheckFamilies(arch string, names []string) error {
	if len(names) == 0 {
		return fmt.Errorf("machine: the default family list for %s is empty", arch)
	}
	for _, n := range names {
		f, ok := families[n]
		if !ok {
			return fmt.Errorf("machine: unknown family %q in the default list for %s", n, arch)
		}
		if f.Arch != arch {
			return fmt.Errorf("machine: family %s is %s, not %s", n, f.Arch, arch)
		}
	}
	return nil
}

// defaults returns the default family list of the arch, in order.
func (z Sizer) defaults(arch string) []string {
	if arch == "arm64" {
		if len(z.FamiliesArm64) > 0 {
			return z.FamiliesArm64
		}
		return DefaultFamiliesArm64
	}
	if len(z.FamiliesX64) > 0 {
		return z.FamiliesX64
	}
	return DefaultFamiliesX64
}

// Restricted tells if the spec limits the machine families: an explicit
// type=, family= or gpu=, or a capability that needs one family kind
// (nested-virt needs Intel). A restricted job never falls back to other
// families than the ones that it names.
func Restricted(s labels.Spec) bool {
	return s.MachineType != "" || s.Family != "" || s.GPU != "" || s.Extras.NestedVirt
}

// Lookup returns the family data.
func Lookup(name string) (Family, bool) {
	f, ok := families[name]
	return f, ok
}

// FamilyOf returns the family part of a machine type name ("n2d-standard-8" -> "n2d").
func FamilyOf(machineType string) string {
	f, _, _ := strings.Cut(machineType, "-")
	return f
}

// Resolve returns the first machine type of the sort (the cheapest per
// unit of work) and its default boot disk type.
func Resolve(s labels.Spec) (machineType, diskType string, err error) {
	c, err := Sizer{}.candidates(s, "")
	if err != nil {
		return "", "", err
	}
	return c[0].MachineType, c[0].DiskType, nil
}

// Candidates returns the machine types that match the spec, the cheapest
// per unit of work first (WorkPrice; the spot price when the spec asks
// for spot), at most MaxCandidates.
// The region selects the price table; an unknown region uses us-central1.
// It uses the zero Sizer (fallback auto, built-in default families).
func Candidates(s labels.Spec, region string) ([]Candidate, error) {
	return Sizer{}.candidates(s, region)
}

func (z Sizer) candidates(s labels.Spec, region string) ([]Candidate, error) {
	// Compute Engine has no odd vCPU counts above 1 (custom and predefined).
	if s.MachineType == "" && s.CPUMax == 0 && s.GPU == "" && s.CPU != 1 && s.CPU%2 != 0 {
		return nil, fmt.Errorf("labels: cpu must be 1 or an even number, got %d", s.CPU)
	}
	var out []Candidate
	var err error
	switch {
	case s.MachineType != "":
		out, err = explicit(s)
	case s.GPU != "":
		out, err = gpuCandidates(s)
	default:
		out, err = z.familyCandidates(s)
	}
	if err != nil {
		return nil, err
	}
	out = fastOnly(s, out)
	for i := range out {
		c := &out[i]
		if c.DiskType == "" {
			c.DiskType = defaultDisk(families[c.Family])
		}
		c.DiskType = classDisk(s, *c)
		if s.DiskType != "" {
			c.DiskType = s.DiskType
		}
		c.Price, c.SpotPrice = price(region, *c)
		if c.DiskType == "hyperdisk-balanced" {
			c.DiskIOPS, c.DiskMBps = z.defaultPerf()
			if s.DiskClass == labels.DiskFast && c.LocalSSDs == 0 {
				c.DiskIOPS, c.DiskMBps = z.fastPerf()
			}
			if c.Price > 0 {
				// Provisioned performance has no spot price: the same
				// price is in both (fastdisk.go).
				p := HyperdiskPerfHour(c.DiskIOPS, c.DiskMBps)
				c.Price, c.SpotPrice = c.Price+p, c.SpotPrice+p
			}
		}
		c.DiskGBHour = DiskPrice(region, c.DiskType)
		if c.DiskType == "hyperdisk-balanced" && c.DiskIOPS == 0 {
			// Google selects the performance by the size and bills the
			// part above the baseline.
			c.DiskGBHour += HyperdiskDefaultPerfGBHour
		}
	}
	key := func(c Candidate) float64 { return WorkPrice(c, s.Spot) }
	sort.SliceStable(out, func(i, j int) bool {
		a, b := key(out[i]), key(out[j])
		if a == 0 || b == 0 { // unknown prices go last
			return a != 0 && b == 0
		}
		return a < b
	})
	return limit(out), nil
}

// limit keeps at most MaxPerFamily candidates of each family and
// MaxCandidates in total, in the given order.
func limit(in []Candidate) []Candidate {
	per := map[string]int{}
	out := in[:0:0]
	for _, c := range in {
		if per[c.Family] >= MaxPerFamily || len(out) >= MaxCandidates {
			continue
		}
		per[c.Family]++
		out = append(out, c)
	}
	return out
}

func explicit(s labels.Spec) ([]Candidate, error) {
	name := FamilyOf(s.MachineType)
	f, known := families[name]
	c := Candidate{MachineType: s.MachineType, Family: name, NestedVirt: s.Extras.NestedVirt}
	if arch := cmp.Or(s.Arch, "x64"); known && f.Arch != "" && f.Arch != arch {
		// Without this check, the VM gets an image of the wrong arch, and
		// GCE refuses the boot disk on each try.
		return nil, fmt.Errorf("machine: type %s is %s; add arch=%s to the labels", s.MachineType, f.Arch, f.Arch)
	}
	// The shape of the type, for the price estimate (price uses CPU and RAMGB).
	c.CPU, c.RAMGB = shapeOf(s.MachineType, f)
	if s.Extras.NestedVirt && known && !f.NestedVirt {
		return nil, fmt.Errorf("machine: family %s does not support nested virtualization; use %s", name, nestedList())
	}
	if s.SMTOff {
		tpc, err := explicitSMT(s.MachineType, f, known, cpuOf(s.MachineType))
		if err != nil {
			return nil, err
		}
		c.ThreadsPerCore = tpc
	}
	if lssdParts[s.MachineType] > 0 {
		// An -lssd type has its local SSD (and its price) also without
		// a label; the launcher tells the agent to mount it.
		c.LocalSSDs = lssdParts[s.MachineType]
	}
	if s.DiskClass == labels.DiskFast && !s.Extras.LocalSSD && c.LocalSSDs == 0 && known && f.LocalSSD == SSDAttach {
		// Else a Hyperdisk family gets a provisioned Hyperdisk boot
		// disk, and the others pd-ssd (classDisk).
		c.CPU = cpuOf(s.MachineType)
		c.AttachSSDs = minAttachSSDs(name, c.CPU)
		c.LocalSSDs = c.AttachSSDs
	}
	if s.DiskClass == labels.DiskSSD && known && f.Hyperdisk {
		return nil, fmt.Errorf("machine: type %s supports only Hyperdisk boot disks, not pd-ssd (disk=ssd)", s.MachineType)
	}
	if s.Extras.LocalSSD {
		switch {
		case lssdParts[s.MachineType] > 0:
			c.LocalSSDs = lssdParts[s.MachineType]
		case known && f.LocalSSD == SSDAttach:
			c.CPU = cpuOf(s.MachineType)
			c.AttachSSDs = minAttachSSDs(name, c.CPU)
			c.LocalSSDs = c.AttachSSDs
		case known && f.LocalSSD == SSDBundle:
			return nil, fmt.Errorf("machine: type %s has no local SSD; use the %s-lssd type", s.MachineType, s.MachineType)
		default:
			return nil, fmt.Errorf("machine: type %s does not support local SSD", s.MachineType)
		}
	}
	if s.GPU != "" {
		if a, ok := attachGPUs[s.GPU]; ok {
			if name != "n1" {
				return nil, fmt.Errorf("machine: gpu %s attaches only to n1 machine types", s.GPU)
			}
			c.GPUType, c.GPUCount = a.Type, s.GPUCount
		} else {
			found := false
			for _, g := range gpuShapes[s.GPU] {
				found = found || g.Name == s.MachineType
			}
			if !found {
				return nil, fmt.Errorf("machine: type %s has no %s GPU", s.MachineType, s.GPU)
			}
			c.GPUCount = s.GPUCount
		}
	}
	return []Candidate{c}, nil
}

func gpuCandidates(s labels.Spec) ([]Candidate, error) {
	if s.Arch == "arm64" {
		return nil, fmt.Errorf("machine: gpu %s needs arch x64", s.GPU)
	}
	cpuLo, cpuHi := s.CPURange()
	ramOK := func(cpu int, gb float64) bool {
		if s.RAMGB == 0 {
			return true // no ram key: the GPU shape decides
		}
		lo, hi := s.RAMRange(cpu)
		return gb >= float64(lo) && (hi < 0 || hi == lo || gb <= float64(hi))
	}
	cpuOK := func(cpu int) bool { return cpu >= cpuLo && (cpuHi < 0 || cpuHi == cpuLo || cpu <= cpuHi) }
	if s.CPUMax == 0 {
		// An exact cpu count is a minimum for GPU shapes.
		cpuOK = func(cpu int) bool { return cpu >= cpuLo }
	}
	allowed := func(fam string) bool {
		pats := s.Families()
		if len(pats) == 0 {
			return true
		}
		return slices.ContainsFunc(pats, func(p string) bool { return match(p, fam) })
	}
	var out []Candidate
	if a, ok := attachGPUs[s.GPU]; ok {
		if !slices.Contains(a.Counts, s.GPUCount) {
			return nil, fmt.Errorf("machine: gpu %s count must be one of %v", s.GPU, a.Counts)
		}
		if s.Extras.LocalSSD || s.Extras.NestedVirt || allowed("n1") {
			f := families["n1"]
			for _, cpu := range f.CPUs {
				for shape, r := range f.Ratios {
					gb := float64(cpu) * r
					if cpu < 4 || !cpuOK(cpu) || !ramOK(cpu, gb) {
						continue
					}
					c := Candidate{MachineType: fmt.Sprintf("n1-%s-%d", shape, cpu), Family: "n1", CPU: cpu, RAMGB: gb,
						GPUType: a.Type, GPUCount: s.GPUCount, NestedVirt: s.Extras.NestedVirt}
					if s.Extras.LocalSSD {
						c.AttachSSDs, c.LocalSSDs = 1, 1
					}
					out = append(out, c)
				}
			}
		}
	} else {
		if s.Extras.LocalSSD {
			return nil, fmt.Errorf("machine: extras local-ssd is not supported with gpu %s", s.GPU)
		}
		if s.Extras.NestedVirt {
			return nil, fmt.Errorf("machine: extras nested-virt is not supported with gpu %s", s.GPU)
		}
		for _, g := range gpuShapes[s.GPU] {
			fam := FamilyOf(g.Name)
			if g.GPUs == s.GPUCount && cpuOK(g.CPU) && ramOK(g.CPU, g.GB) && allowed(fam) {
				out = append(out, Candidate{MachineType: g.Name, Family: fam, CPU: g.CPU, RAMGB: g.GB, GPUCount: g.GPUs,
					DiskType: "pd-balanced"})
			}
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("machine: no machine type has %d %s GPU(s) with cpu=%s ram=%s family=%q",
			s.GPUCount, s.GPU, rangeText(s.CPURange()), ramText(s), s.Family)
	}
	return out, nil
}

func (z Sizer) familyCandidates(s labels.Spec) ([]Candidate, error) {
	names, err := z.expandFamilies(s)
	if err != nil {
		return nil, err
	}
	cpuLo, cpuHi := s.CPURange()
	var out []Candidate
	var why []string
	for _, name := range names {
		f := families[name]
		lo, hi, tpc := smtRange(f, s, cpuLo, cpuHi)
		cs := shapes(f, s, lo, hi)
		if len(cs) == 0 {
			why = append(why, fmt.Sprintf("%s: shapes vCPU %v, GB per vCPU %v", name, f.CPUs, f.Ratios))
		}
		for i := range cs {
			cs[i].ThreadsPerCore = tpc
		}
		out = append(out, cs...)
	}
	if len(out) == 0 {
		msg := ""
		if s.SMTOff {
			msg = " (smt=off: a family with 2 threads per core needs the type with 2 × cpu vCPUs)"
		}
		if s.RAMGB > 0 {
			msg += fmt.Sprintf(" (ram=N needs a usable memory of %.0f %% of N GiB: the nominal memory × the usable ratio of the family)", RAMFloor*100)
		}
		return nil, fmt.Errorf("machine: no machine type has cpu=%s ram=%s%s; %s",
			rangeText(cpuLo, cpuHi), ramText(s), msg, strings.Join(why, "; "))
	}
	return out, nil
}

// shapes returns the predefined (and, if needed, custom) shapes of f that match s.
func shapes(f Family, s labels.Spec, cpuLo, cpuHi int) []Candidate {
	var out []Candidate
	add := func(mt string, cpu int, gb float64) {
		c := Candidate{MachineType: mt, Family: f.Name, CPU: cpu, RAMGB: gb, NestedVirt: s.Extras.NestedVirt}
		if s.Extras.LocalSSD || s.DiskClass == labels.DiskFast {
			switch f.LocalSSD {
			case SSDBundle:
				n := lssdParts[c.MachineType+"-lssd"]
				switch {
				case n > 0:
					c.MachineType += "-lssd"
					c.LocalSSDs = n
				case s.Extras.LocalSSD:
					return // no -lssd variant of this shape
				} // disk=fast: the shape with a provisioned Hyperdisk or a pd-ssd boot disk
			case SSDAttach:
				c.AttachSSDs = minAttachSSDs(f.Name, cpu)
				c.LocalSSDs = c.AttachSSDs
			}
		}
		out = append(out, c)
	}
	inRange := func(cpu int) bool { return cpu >= cpuLo && (cpuHi < 0 || cpu <= cpuHi) }
	shapeNames := make([]string, 0, len(f.Ratios))
	for k := range f.Ratios {
		shapeNames = append(shapeNames, k)
	}
	slices.Sort(shapeNames)
	for _, cpu := range f.CPUs {
		if !inRange(cpu) {
			continue
		}
		for _, shape := range shapeNames {
			gb := nominalGB(f, shape, cpu)
			if fitsRAM(s, f, cpu, float64(cpu)*f.Ratios[shape], gb) {
				add(fmt.Sprintf("%s-%s-%d", f.Name, shape, cpu), cpu, gb)
			}
		}
	}
	isRange := s.CPUMax != 0 || s.RAMMax != 0
	if f.Custom && (len(out) == 0 || isRange) && !(s.Extras.LocalSSD && f.LocalSSD == SSDBundle) {
		// One custom shape: the smallest valid vCPU count and memory in the range.
		for cpu := cpuLo; cpuHi < 0 && cpu <= cpuLo*2 || cpu <= cpuHi || cpu == cpuLo; cpu++ {
			if !customCPU(f.Name, cpu) {
				continue
			}
			lo, hi := s.RAMRange(cpu)
			gb := max(customGB(s, f, lo), float64(cpu)*f.CustomGB[0])
			if gb > float64(cpu)*f.CustomGB[1] || (hi >= 0 && gb > float64(hi)) {
				continue
			}
			mt := fmt.Sprintf("%s-custom-%d-%d", f.Name, cpu, int(gb*1024))
			if !slices.ContainsFunc(out, func(c Candidate) bool { return c.CPU == cpu && c.RAMGB == gb }) {
				add(mt, cpu, gb)
			}
			break
		}
	}
	return out
}

// customCPU tells if a custom machine type of the family can have cpu vCPUs.
// Source: Compute Engine docs, "Create a VM with a custom machine type".
func customCPU(family string, cpu int) bool {
	switch family {
	case "e2":
		return cpu >= 2 && cpu <= 32 && cpu%2 == 0
	case "n2":
		return cpu >= 2 && (cpu <= 30 && cpu%2 == 0 || cpu <= 80 && cpu%4 == 0)
	case "n2d":
		return slices.Contains([]int{2, 4, 8, 16, 32, 48, 64, 80, 96}, cpu)
	case "n4":
		return cpu >= 2 && (cpu <= 16 && cpu%2 == 0 || cpu <= 80 && cpu%4 == 0)
	}
	return false
}

// expandFamilies turns the family key into family names, in order. A spec
// without a family key gets the default families (see Restricted).
func (z Sizer) expandFamilies(s labels.Spec) ([]string, error) {
	pats := s.Families()
	if len(pats) == 0 {
		return z.defaultFamilies(s)
	}
	all := make([]string, 0, len(families))
	for n := range families {
		all = append(all, n)
	}
	slices.Sort(all)
	var out, skipped []string
	for _, p := range pats {
		exact := !strings.HasSuffix(p, "*")
		if exact {
			f, ok := families[p]
			if !ok {
				return nil, fmt.Errorf("machine: unknown family %q; use type=<machine-type> for other families", p)
			}
			if err := supports(f, s); err != nil {
				if len(pats) == 1 {
					return nil, err
				}
				skipped = append(skipped, err.Error())
				continue
			}
			if !slices.Contains(out, p) {
				out = append(out, p)
			}
			continue
		}
		for _, n := range all {
			if match(p, n) && supports(families[n], s) == nil && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	if len(out) == 0 {
		msg := fmt.Sprintf("machine: no family in %q matches arch=%s", s.Family, s.Arch)
		if len(skipped) > 0 {
			msg += ": " + strings.Join(skipped, "; ")
		}
		return nil, fmt.Errorf("%s", msg)
	}
	return out, nil
}

// defaultFamilies returns the families of a spec without a family key.
//   - nested-virt: n2 only (restricted; the default n2d is AMD, and nested
//     virtualization needs Intel).
//   - fallback off: the first default family that supports the spec and
//     has a shape for it.
//   - fallback auto: each default family that supports the spec.
func (z Sizer) defaultFamilies(s labels.Spec) ([]string, error) {
	if s.Extras.NestedVirt && s.Arch != "arm64" {
		return []string{"n2"}, supports(families["n2"], s)
	}
	list := z.defaults(s.Arch)
	if Restricted(s) || z.Fallback == FallbackOff {
		// The first family of the list that supports the spec and has a
		// shape for it (c3d has no 2 vCPU shape). When no family has it,
		// the error of the first family.
		cpuLo, cpuHi := s.CPURange()
		for _, n := range list {
			if f, ok := families[n]; ok && supports(f, s) == nil {
				if lo, hi, _ := smtRange(f, s, cpuLo, cpuHi); len(shapes(f, s, lo, hi)) > 0 {
					return []string{n}, nil
				}
			}
		}
		f, ok := families[list[0]]
		if !ok {
			return nil, fmt.Errorf("machine: unknown default family %q", list[0])
		}
		return list[:1], supports(f, s)
	}
	var out, why []string
	for _, n := range list {
		f, ok := families[n]
		if !ok {
			continue
		}
		if err := supports(f, s); err != nil {
			why = append(why, err.Error())
			continue
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("machine: no default family supports the spec: %s", strings.Join(why, "; "))
	}
	return out, nil
}

// supports checks the arch and the capabilities that the spec needs.
func supports(f Family, s labels.Spec) error {
	switch {
	case s.Arch != "" && f.Arch != s.Arch:
		return fmt.Errorf("machine: family %s is %s, not %s", f.Name, f.Arch, s.Arch)
	case s.Spot && !f.Spot:
		return fmt.Errorf("machine: family %s does not support spot", f.Name)
	case s.Extras.NestedVirt && !f.NestedVirt:
		return fmt.Errorf("machine: family %s does not support nested virtualization; use %s", f.Name, nestedList())
	case s.Extras.LocalSSD && f.LocalSSD == SSDNone:
		return fmt.Errorf("machine: family %s does not support local SSD", f.Name)
	case s.SMTOff && f.ThreadsPerCore == 0:
		return errSMT(f.Name)
	case strings.HasPrefix(s.DiskType, "pd-") && f.Hyperdisk:
		return fmt.Errorf("machine: family %s supports only Hyperdisk boot disks, not %s", f.Name, s.DiskType)
	case s.DiskClass == labels.DiskSSD && f.Hyperdisk:
		return fmt.Errorf("machine: family %s supports only Hyperdisk boot disks, not pd-ssd (disk=ssd)", f.Name)
	}
	return nil
}

func nestedList() string {
	var n []string
	for name, f := range families {
		if f.NestedVirt {
			n = append(n, name)
		}
	}
	slices.Sort(n)
	return strings.Join(n, ", ")
}

// match tells if a family pattern ("c4*" or "n2d") matches the family name.
func match(pattern, name string) bool {
	if p, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(name, p)
	}
	return pattern == name
}

// minAttachSSDs returns the smallest allowed number of attached local SSD
// disks for the vCPU count. Source: Compute Engine docs, "About Local SSD
// disks", valid disk counts for N1, N2 and N2D.
func minAttachSSDs(family string, cpu int) int {
	switch family {
	case "n2":
		switch {
		case cpu <= 10:
			return 1
		case cpu <= 20:
			return 2
		case cpu <= 40:
			return 4
		case cpu <= 80:
			return 8
		}
		return 16
	case "n2d":
		switch {
		case cpu <= 16:
			return 1
		case cpu <= 48:
			return 2
		case cpu <= 80:
			return 4
		}
		return 8
	}
	return 1
}

// shapeOf returns the vCPUs and the GB of RAM of a predefined type
// (FAMILY-KIND-CPU, with the GB per vCPU of KIND) or a custom type
// (FAMILY-custom-CPU-MB, also with "-ext"). It returns 0, 0 when it does
// not know the shape (for example shared-core types).
func shapeOf(machineType string, f Family) (int, float64) {
	parts := strings.Split(strings.TrimSuffix(machineType, "-ext"), "-")
	if len(parts) >= 4 && parts[1] == "custom" {
		var cpu, mb int
		fmt.Sscanf(parts[2], "%d", &cpu)
		fmt.Sscanf(parts[3], "%d", &mb)
		return cpu, float64(mb) / 1024
	}
	cpu := cpuOf(machineType)
	if cpu == 0 || len(parts) < 3 {
		return 0, 0
	}
	if _, ok := f.Ratios[parts[1]]; ok {
		return cpu, nominalGB(f, parts[1], cpu)
	}
	return cpu, 0
}

func cpuOf(machineType string) int {
	parts := strings.Split(machineType, "-")
	if len(parts) >= 3 {
		var n int
		fmt.Sscanf(parts[2], "%d", &n)
		return n
	}
	return 0
}

func rangeText(lo, hi int) string {
	switch {
	case hi == lo:
		return fmt.Sprint(lo)
	case hi < 0:
		return fmt.Sprintf("%d+", lo)
	}
	return fmt.Sprintf("%d+%d", lo, hi)
}

func ramText(s labels.Spec) string {
	if s.RAMGB == 0 {
		return "4/vCPU"
	}
	if s.RAMMax == 0 {
		return fmt.Sprint(s.RAMGB)
	}
	return rangeText(s.RAMGB, s.RAMMax)
}

func defaultDisk(f Family) string {
	if f.Hyperdisk {
		return "hyperdisk-balanced"
	}
	return "pd-balanced"
}

// DiskGBHour is the price of the boot disk types in USD per GiB-hour in
// us-central1 (capacity only). DiskPrice has the price of a region.
// Hyperdisk Balanced includes 3,000 IOPS and 140 MiB/s. A disk with no
// provisioned value gets more, and Google bills it: BootDiskHour and the
// candidate price have that part (fastdisk.go). pd-standard is free up to 30 GB-month per account; the
// estimate does not use that free tier.
var DiskGBHour = diskRates["us-central1"]

// DiskPrice returns the price of a disk type in USD per GiB-hour in a
// region. A region without the price uses the us-central1 price.
func DiskPrice(region, diskType string) float64 {
	if p, ok := diskRates[region][diskType]; ok {
		return p
	}
	return DiskGBHour[diskType]
}

// BootDiskHour returns the price in USD per hour of a boot disk: the
// capacity, and the Hyperdisk performance above the baseline. iops 0:
// the create call has no value (Google selects by the size).
func BootDiskHour(region, diskType string, gb, iops, mbps int) float64 {
	usd := float64(gb) * DiskPrice(region, diskType)
	if diskType != "hyperdisk-balanced" {
		return usd
	}
	if iops == 0 {
		return usd + float64(gb)*HyperdiskDefaultPerfGBHour
	}
	return usd + HyperdiskPerfHour(iops, mbps)
}

// LocalSSDPrice returns the local SSD price of a family in a region in USD
// per GiB-hour, on-demand and spot. Some families (c4, c4a, c4d) have their
// own SKU; the others use the general local SSD SKU. A region without the
// price uses us-central1. A spot price of 0 in the table means the
// on-demand price.
func LocalSSDPrice(region, family string) (od, spot float64) {
	for _, r := range []string{region, "us-central1"} {
		for _, f := range []string{family, ""} {
			if p, ok := localSSDRates[r][f]; ok {
				return p[0], cmp.Or(p[1], p[0])
			}
		}
	}
	return 0, 0
}

// rate is the price of one vCPU and one GB per hour, on-demand and spot.
type rate struct{ CPU, GB, SpotCPU, SpotGB float64 }

// customRate is the price of a custom machine type per hour: one vCPU, one
// GB up to the family limit, and one GB of extended memory above it.
type customRate struct{ CPU, GB, ExtGB, SpotCPU, SpotGB, SpotExtGB float64 }

// customPrice returns the on-demand and spot price per hour of a custom
// shape. Memory above f.CustomGB[1] per vCPU is extended memory.
func (r customRate) price(f Family, cpu int, gb float64) (od, spot float64) {
	base, ext := gb, 0.0
	if lim := f.CustomGB[1] * float64(cpu); lim > 0 && gb > lim {
		base, ext = lim, gb-lim
	}
	od = r.CPU*float64(cpu) + r.GB*base + r.ExtGB*ext
	if r.SpotCPU > 0 && r.SpotGB > 0 && (ext == 0 || r.SpotExtGB > 0) {
		spot = r.SpotCPU*float64(cpu) + r.SpotGB*base + r.SpotExtGB*ext
	}
	return od, spot
}

// price returns the on-demand and spot price per hour of the candidate.
func price(region string, c Candidate) (od, spot float64) {
	if region == "" || (familyRates[region] == nil && typePrices[region] == nil) {
		region = "us-central1"
	}
	custom := strings.Contains(c.MachineType, "-custom-")
	if p, ok := typePrices[region][c.MachineType]; ok {
		od, spot = p[0], p[1]
	} else if cr, ok := customRates[region][c.Family]; ok && custom && c.CPU > 0 {
		od, spot = cr.price(families[c.Family], c.CPU, c.RAMGB)
	} else if r, ok := familyRates[region][c.Family]; ok && c.CPU > 0 {
		od = r.CPU*float64(c.CPU) + r.GB*c.RAMGB
		spot = r.SpotCPU*float64(c.CPU) + r.SpotGB*c.RAMGB
		if custom {
			// No custom SKU price: custom machine types cost about 5% more
			// than predefined ones.
			od, spot = od*1.05, spot*1.05
		}
	} else {
		return 0, 0
	}
	ssdOD, ssdSpot := LocalSSDPrice(region, c.Family)
	gb := float64(c.LocalSSDs * LocalSSDGB)
	return od + gb*ssdOD, cmp.Or(spot, od) + gb*ssdSpot
}

// TypePrice returns the on-demand and the spot price of a machine type
// in a region in USD per hour, from the price catalog. It returns 0, 0
// when the catalog has no price for the type in the region (no fallback
// to us-central1). When the catalog has no spot price, spot is the
// on-demand price.
func TypePrice(region, machineType string) (od, spot float64) {
	if familyRates[region] == nil && typePrices[region] == nil {
		return 0, 0
	}
	name := FamilyOf(machineType)
	f, known := families[name]
	if !known {
		return 0, 0
	}
	c := Candidate{MachineType: machineType, Family: name}
	c.CPU, c.RAMGB = shapeOf(machineType, f)
	if _, ok := typePrices[region][machineType]; !ok {
		if _, ok := familyRates[region][name]; !ok || c.CPU == 0 || c.RAMGB == 0 {
			return 0, 0
		}
	}
	return price(region, c)
}

// HomePrice returns the on-demand and the spot price of a machine type
// with its local SSDs in USD per hour. ssds is the number of attached
// disks; an -lssd type has its own disks. A region with no price for the
// type gives the us-central1 price. 0, 0: no price in both regions.
func HomePrice(region, machineType string, ssds int) (od, spot float64) {
	for _, r := range []string{region, "us-central1"} {
		if p, ok := typePrices[r][machineType]; ok {
			od, spot = p[0], cmp.Or(p[1], p[0])
		} else {
			od, spot = TypePrice(r, machineType)
		}
		if od > 0 {
			ssdOD, ssdSpot := LocalSSDPrice(r, FamilyOf(machineType))
			gb := float64((ssds + lssdParts[machineType]) * LocalSSDGB)
			return od + gb*ssdOD, spot + gb*ssdSpot
		}
	}
	return 0, 0
}

// The price of the external IP of a running VM in USD per hour (Cloud
// Billing Catalog API; docs/cost.md, "Other unit prices"). A stopped or
// suspended VM has no ephemeral IP.
const (
	ExternalIPHour     = 0.005
	ExternalIPSpotHour = 0.0025
)

// RateTable returns a copy of the family rates: region -> family ->
// {vCPU, GB, spot vCPU, spot GB} per hour. The price generator compares
// a new snapshot with it.
func RateTable() map[string]map[string][4]float64 {
	out := map[string]map[string][4]float64{}
	for r, m := range familyRates {
		out[r] = map[string][4]float64{}
		for f, v := range m {
			out[r][f] = [4]float64{v.CPU, v.GB, v.SpotCPU, v.SpotGB}
		}
	}
	return out
}

// TypeTable returns a copy of the GPU machine type prices: region ->
// machine type -> {on-demand, spot} per hour.
func TypeTable() map[string]map[string][2]float64 {
	out := map[string]map[string][2]float64{}
	for r, m := range typePrices {
		out[r] = map[string][2]float64{}
		for t, v := range m {
			out[r][t] = v
		}
	}
	return out
}

// FamilyNames returns the names of the machine families, sorted.
func FamilyNames() []string {
	out := make([]string, 0, len(families))
	for n := range families {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// GPUMachineType is a machine type with built-in GPUs.
type GPUMachineType struct {
	Name string
	CPU  int
	GB   float64
	GPUs int
	Kind string // the GPU label value: l4, a100, a100-80gb, h100
}

// GPUMachineTypes returns the machine types with built-in GPUs.
func GPUMachineTypes() []GPUMachineType {
	var out []GPUMachineType
	for kind, list := range gpuShapes {
		for _, g := range list {
			out = append(out, GPUMachineType{g.Name, g.CPU, g.GB, g.GPUs, kind})
		}
	}
	slices.SortFunc(out, func(a, b GPUMachineType) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// CustomCPU tells if a custom machine type of the family can have cpu vCPUs.
func CustomCPU(family string, cpu int) bool { return customCPU(family, cpu) }

// classDisk returns the boot disk type of the candidate for the disk
// class of the spec (labels.Disk*). The family default stays where the
// class does not apply: a Hyperdisk family, or disk=fast with a local SSD.
func classDisk(s labels.Spec, c Candidate) string {
	f, known := families[c.Family]
	hyper := known && f.Hyperdisk
	switch s.DiskClass {
	case labels.DiskStandard:
		if !hyper {
			return "pd-balanced"
		}
	case labels.DiskSSD:
		if !hyper {
			return "pd-ssd"
		}
	case labels.DiskFast:
		if c.LocalSSDs == 0 && !hyper {
			return "pd-ssd"
		}
	}
	return c.DiskType
}

// fastOnly keeps the candidates of the best disk=fast tier (fastdisk.go):
// the local SSD shapes when there is one, else the Hyperdisk shapes
// (provisioned IOPS) when there is one, else all (pd-ssd). A slower tier
// is the fallback of a family or a shape without the faster disk, not a
// cheaper choice in the same plan.
func fastOnly(s labels.Spec, in []Candidate) []Candidate {
	if s.DiskClass != labels.DiskFast || len(in) == 0 {
		return in
	}
	best := tierPDSSD
	for _, c := range in {
		best = min(best, fastTier(c))
	}
	return slices.DeleteFunc(in, func(c Candidate) bool { return fastTier(c) != best })
}

// PriceRegion tells if the price data has the region.
func PriceRegion(region string) bool {
	return familyRates[region] != nil || typePrices[region] != nil
}
