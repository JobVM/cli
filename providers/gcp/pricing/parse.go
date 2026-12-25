// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pricing

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jobvm/cli/providers/gcp/dbprice"
)

// Rate is the price of one vCPU and one GiB of memory per hour, on-demand
// and spot. 0 means that the catalog has no price.
type Rate struct {
	CPU     float64 `json:"cpu"`
	GB      float64 `json:"gb"`
	SpotCPU float64 `json:"spot_cpu"`
	SpotGB  float64 `json:"spot_gb"`
}

// CustomRate is the price of a custom machine type per hour: one vCPU, one
// GiB of memory up to the family limit, and one GiB of extended memory
// above the limit.
type CustomRate struct {
	CPU       float64 `json:"cpu"`
	GB        float64 `json:"gb"`
	ExtGB     float64 `json:"ext_gb"`
	SpotCPU   float64 `json:"spot_cpu"`
	SpotGB    float64 `json:"spot_gb"`
	SpotExtGB float64 `json:"spot_ext_gb"`
}

// Pair is an on-demand and a spot price.
type Pair struct {
	OnDemand float64 `json:"on_demand"`
	Spot     float64 `json:"spot"`
}

// RunRate has the Cloud Run prices of one region, per vCPU-second and per
// GiB-second.
type RunRate struct {
	Tier          int     `json:"tier"` // request-based price tier: 1 or 2, 0 unknown
	RequestCPU    float64 `json:"request_cpu"`
	RequestGB     float64 `json:"request_gb"`
	InstanceCPU   float64 `json:"instance_cpu"`
	InstanceGB    float64 `json:"instance_gb"`
	JobCPU        float64 `json:"job_cpu"`
	JobGB         float64 `json:"job_gb"`
	DelayedJobCPU float64 `json:"delayed_job_cpu"`
	DelayedJobGB  float64 `json:"delayed_job_gb"`
}

// Book has all prices that JobVM uses. Prices are USD. Hourly prices are
// per hour, disk and local SSD prices per GiB-hour, Cloud Run prices per
// second.
type Book struct {
	Date   string `json:"date"`
	Source string `json:"source"`
	// Families: region -> family -> rate of the predefined machine types.
	// It has all families of the catalog, also the ones that JobVM does
	// not use.
	Families map[string]map[string]Rate `json:"families"`
	// Custom: region -> family -> rate of the custom machine types.
	Custom map[string]map[string]CustomRate `json:"custom"`
	// Types: region -> machine type -> price per hour. GPU machine types;
	// the price includes the GPUs.
	Types map[string]map[string]Pair `json:"types"`
	// GPUs: region -> GPU SKU name -> price per GPU-hour.
	GPUs map[string]map[string]Pair `json:"gpus"`
	// LocalSSD: region -> family -> price per GiB-hour. The family ""
	// is the general SKU (n1, n2, n2d, c3, c3d and others).
	LocalSSD map[string]map[string]Pair `json:"local_ssd"`
	// Disks: region -> disk type -> price per GiB-hour (capacity only).
	Disks map[string]map[string]float64 `json:"disks"`
	// WindowsVCPUHour is the Windows Server license per vCPU-hour.
	WindowsVCPUHour float64            `json:"windows_vcpu_hour"`
	Run             map[string]RunRate `json:"run"`
	// RunRequest is the price of one Cloud Run request after the free
	// requests (RunFreeRequests per month and billing account).
	RunRequest      float64  `json:"run_request"`
	RunFreeRequests float64  `json:"run_free_requests"`
	Notes           []string `json:"notes,omitempty"`
	// Firestore: region -> the prices of the console database. Its date is its
	// own: the flag -firestore updates only this part.
	Firestore     map[string]dbprice.Rate `json:"firestore,omitempty"`
	FirestoreDate string                  `json:"firestore_date,omitempty"`
}

// NewBook returns an empty book.
func NewBook() *Book {
	return &Book{
		Families: map[string]map[string]Rate{}, Custom: map[string]map[string]CustomRate{},
		Types: map[string]map[string]Pair{}, GPUs: map[string]map[string]Pair{},
		LocalSSD: map[string]map[string]Pair{}, Disks: map[string]map[string]float64{},
		Run: map[string]RunRate{},
	}
}

// The SKU description patterns. The descriptions are not a stable API;
// a test with real SKUs checks them.
var (
	// "N2D AMD Custom Extended Instance Ram running in Americas",
	// "Spot Preemptible C4A Arm Instance Core running in Americas".
	instanceRe = regexp.MustCompile(`^(Spot Preemptible )?(.+?) (?:Instance )?(Core|Ram) running in .+$`)
	// The family part: "N2D AMD Custom Extended", "N1 Predefined", "A3Plus".
	familyRe = regexp.MustCompile(`^([A-Z][A-Za-z0-9]*(?:-[A-Z0-9]+)*)(?: AMD| Arm| Predefined)?( Custom)?( Extended)?$`)
	lssdRe   = regexp.MustCompile(`^(Spot Preemptible )?([A-Z][A-Z0-9-]*) Instance Local SSD running in .+$`)
	lssdAny  = regexp.MustCompile(`^SSD backed Local Storage( attached to Spot Preemptible VMs)?( in .+)?$`)
	diskRe   = regexp.MustCompile(`^(Balanced PD Capacity|SSD backed PD Capacity|Storage PD Capacity|Hyperdisk Balanced Capacity)( in .+)?$`)
	gpuRe    = regexp.MustCompile(`^((?:Nvidia |NVIDIA )?[A-Za-z0-9 ]+ GPU)( attached to Spot Preemptible VMs)? running in .+$`)
	runReqRe = regexp.MustCompile(`^Services (CPU|Memory)( Tier 2)? \(Request-based billing\)$`)
	runInsRe = regexp.MustCompile(`^Services (CPU|Memory) \(Instance-based billing\) in .+$`)
	runJobRe = regexp.MustCompile(`^(Delayed )?Jobs (CPU|Memory) in .+$`)
)

// sharedRe matches the SKUs of the f1-micro and g1-small machine types.
var sharedRe = regexp.MustCompile(`^(Spot Preemptible )?(Micro Instance with burstable CPU|Small Instance with 1 VCPU) running in .+$`)

var sharedSKU = map[string]string{
	"Micro Instance with burstable CPU": "f1-micro",
	"Small Instance with 1 VCPU":        "g1-small",
}

// SharedCore is a shared-core machine type. CPU is the billed vCPU
// amount: e2-micro, e2-small and e2-medium bill 12.5 %, 25 % and 50 % of
// 2 vCPUs at the e2 rate (Compute Engine docs, "Shared-core machine
// types"). f1-micro and g1-small have their own SKU per type.
type SharedCore struct {
	Name, Family string
	VCPUs        int     // vCPUs that the VM sees
	CPU          float64 // billed vCPU amount (e2 only)
	GB           float64
}

// SharedCoreTypes are the shared-core machine types.
var SharedCoreTypes = []SharedCore{
	{"e2-micro", "e2", 2, 0.25, 1},
	{"e2-small", "e2", 2, 0.5, 2},
	{"e2-medium", "e2", 2, 1, 4},
	{"f1-micro", "n1", 1, 0, 0.6},
	{"g1-small", "n1", 1, 0, 1.7},
}

// WindowsSKU is the description of the Windows Server license SKU that
// JobVM uses (the Windows image is Windows Server 2025 Datacenter).
const WindowsSKU = "Licensing Fee for Windows Server 2025 Datacenter Edition on VM"

var diskTypes = map[string]string{
	"Balanced PD Capacity":        "pd-balanced",
	"SSD backed PD Capacity":      "pd-ssd",
	"Storage PD Capacity":         "pd-standard",
	"Hyperdisk Balanced Capacity": "hyperdisk-balanced",
}

// GPUType is a machine type with built-in GPUs.
type GPUType struct {
	Name   string
	Family string // the core and memory SKU family ("g2", "a2", "a3", "a3plus")
	GPU    string // the GPU SKU name
	CPU    int
	GB     float64
	GPUs   int
}

// slot collects the candidates of one price. The SKU with the fewest
// service regions wins (a SKU for one region before a SKU for a
// multi-region group).
type slot struct {
	price float64
	n     int
	sku   string
}

type collector struct {
	vals  map[string]map[string]slot // key -> region -> slot
	notes []string
}

func (c *collector) put(key string, s SKU, price float64) {
	if c.vals == nil {
		c.vals = map[string]map[string]slot{}
	}
	m := c.vals[key]
	if m == nil {
		m = map[string]slot{}
		c.vals[key] = m
	}
	n := len(s.ServiceRegions)
	for _, r := range s.ServiceRegions {
		old, ok := m[r]
		switch {
		case !ok || n < old.n:
			m[r] = slot{price, n, s.SKUID}
		case n == old.n && price != old.price:
			c.notes = append(c.notes, fmt.Sprintf("%s in %s: SKUs %s and %s have different prices (%g, %g); kept %s",
				key, r, old.sku, s.SKUID, old.price, price, old.sku))
		}
	}
}

func (c *collector) get(key, region string) float64 { return c.vals[key][region].price }

func (c *collector) regions(prefix string) []string {
	set := map[string]bool{}
	for k, m := range c.vals {
		if strings.HasPrefix(k, prefix) {
			for r := range m {
				set[r] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for r := range set {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// familyKey turns the family part of a SKU description into a family name
// and a kind ("", "custom" or "ext").
func familyKey(name string) (fam, kind string, ok bool) {
	switch name { // "Custom" alone: N1 custom
	case "Custom":
		return "n1", "custom", true
	case "Custom Extended":
		return "n1", "ext", true
	}
	m := familyRe.FindStringSubmatch(name)
	if m == nil {
		return "", "", false
	}
	fam = strings.ToLower(m[1])
	switch {
	case m[3] != "":
		kind = "ext"
	case m[2] != "":
		kind = "custom"
	}
	return fam, kind, true
}

// perHour converts a price to the unit of the book: memory per GiB, disk
// per GiB-hour.
func perHour(unit string, p float64) (float64, bool) {
	switch unit {
	case "h", "GiBy.h":
		return p, true
	case "GBy.h":
		return p * GiBPerGB, true
	case "GiBy.mo":
		return round9(p / HoursPerMonth), true
	case "GBy.mo":
		return round9(p * GiBPerGB / HoursPerMonth), true
	}
	return 0, false
}

// Parse turns Compute Engine and Cloud Run SKUs into a book. gpuTypes are
// the GPU machine types to price.
func Parse(skus []SKU, gpuTypes []GPUType) *Book {
	b := NewBook()
	var c collector
	units := map[string]bool{}
	for _, s := range skus {
		d := clean(s.Description)
		ut := s.Category.UsageType
		if ut != "OnDemand" && ut != "Preemptible" {
			continue
		}
		p, free := s.Price()
		unit := s.Unit()
		switch {
		case instanceRe.MatchString(d):
			m := instanceRe.FindStringSubmatch(d)
			fam, kind, ok := familyKey(m[2])
			if !ok {
				continue
			}
			h, ok := perHour(unit, p)
			if !ok {
				units[d+" ("+unit+")"] = true
				continue
			}
			spot := ""
			if m[1] != "" {
				spot = "spot "
			}
			c.put(fmt.Sprintf("vm %s%s %s %s", spot, fam, kind, strings.ToLower(m[3])), s, h)
		case lssdRe.MatchString(d) && s.Category.ResourceGroup == "LocalSSD":
			m := lssdRe.FindStringSubmatch(d)
			h, ok := perHour(unit, p)
			if !ok {
				continue
			}
			c.put(fmt.Sprintf("lssd %v %s", m[1] != "", strings.ToLower(m[2])), s, h)
		case lssdAny.MatchString(d):
			m := lssdAny.FindStringSubmatch(d)
			if h, ok := perHour(unit, p); ok {
				c.put(fmt.Sprintf("lssd %v ", m[1] != ""), s, h)
			}
		case diskRe.MatchString(d):
			m := diskRe.FindStringSubmatch(d)
			if h, ok := perHour(unit, p); ok {
				c.put("disk "+diskTypes[m[1]], s, h)
			}
		case s.Category.ResourceGroup == "GPU" && gpuRe.MatchString(d):
			m := gpuRe.FindStringSubmatch(d)
			if unit == "h" {
				c.put(fmt.Sprintf("gpu %v %s", m[2] != "", m[1]), s, p)
			}
		case sharedRe.MatchString(d) && unit == "h":
			m := sharedRe.FindStringSubmatch(d)
			c.put(fmt.Sprintf("shared %v %s", m[1] != "", sharedSKU[m[2]]), s, p)
		case d == WindowsSKU:
			b.WindowsVCPUHour = p
		case runReqRe.MatchString(d):
			m := runReqRe.FindStringSubmatch(d)
			c.put(fmt.Sprintf("run req %s %v", m[1], m[2] != ""), s, p)
		case runInsRe.MatchString(d):
			m := runInsRe.FindStringSubmatch(d)
			c.put("run ins "+m[1], s, p)
		case runJobRe.MatchString(d):
			m := runJobRe.FindStringSubmatch(d)
			c.put(fmt.Sprintf("run job %v %s", m[1] != "", m[2]), s, p)
		case d == "Requests" && s.Category.ServiceDisplayName != "Compute Engine":
			b.RunRequest, b.RunFreeRequests = p, free
		}
	}
	for u := range units {
		b.Notes = append(b.Notes, "unknown unit, skipped: "+u)
	}

	// Machine families.
	fams := map[string]bool{}
	for k := range c.vals {
		f := strings.Fields(k)
		if f[0] == "vm" {
			if f[1] == "spot" {
				fams[f[2]] = true
			} else {
				fams[f[1]] = true
			}
		}
	}
	for _, r := range c.regions("vm ") {
		for fam := range fams {
			g := func(spot bool, kind, res string) float64 {
				s := ""
				if spot {
					s = "spot "
				}
				return c.get(fmt.Sprintf("vm %s%s %s %s", s, fam, kind, res), r)
			}
			if cpu, gb := g(false, "", "core"), g(false, "", "ram"); cpu > 0 && gb > 0 {
				setMap(b.Families, r, fam, Rate{CPU: cpu, GB: gb, SpotCPU: g(true, "", "core"), SpotGB: g(true, "", "ram")})
			}
			if cpu, gb := g(false, "custom", "core"), g(false, "custom", "ram"); cpu > 0 && gb > 0 {
				setMap(b.Custom, r, fam, CustomRate{CPU: cpu, GB: gb, ExtGB: g(false, "ext", "ram"),
					SpotCPU: g(true, "custom", "core"), SpotGB: g(true, "custom", "ram"), SpotExtGB: g(true, "ext", "ram")})
			}
		}
	}
	// GPUs and GPU machine types.
	for k, m := range c.vals {
		f := strings.SplitN(k, " ", 3)
		if f[0] != "gpu" {
			continue
		}
		for r, s := range m {
			p := b.GPUs[r][f[2]]
			if f[1] == "true" {
				p.Spot = s.price
			} else {
				p.OnDemand = s.price
			}
			setMap(b.GPUs, r, f[2], p)
		}
	}
	for r, fr := range b.Families {
		for _, t := range gpuTypes {
			rate, ok := fr[t.Family]
			g, gok := b.GPUs[r][t.GPU]
			if !ok || !gok || g.OnDemand == 0 {
				continue
			}
			p := Pair{OnDemand: rate.CPU*float64(t.CPU) + rate.GB*t.GB + g.OnDemand*float64(t.GPUs)}
			if rate.SpotCPU > 0 && rate.SpotGB > 0 && g.Spot > 0 {
				p.Spot = rate.SpotCPU*float64(t.CPU) + rate.SpotGB*t.GB + g.Spot*float64(t.GPUs)
			}
			setMap(b.Types, r, t.Name, p)
		}
	}
	// Shared-core types: f1-micro and g1-small have one SKU per type; the
	// e2 shared-core types use the e2 rates for a part of 2 vCPUs.
	for k, m := range c.vals {
		f := strings.SplitN(k, " ", 3)
		if f[0] != "shared" {
			continue
		}
		for r, s := range m {
			p := b.Types[r][f[2]]
			if f[1] == "true" {
				p.Spot = s.price
			} else {
				p.OnDemand = s.price
			}
			setMap(b.Types, r, f[2], p)
		}
	}
	for r, fr := range b.Families {
		e2, ok := fr["e2"]
		if !ok {
			continue
		}
		for _, t := range SharedCoreTypes {
			if t.Family != "e2" {
				continue
			}
			p := Pair{OnDemand: e2.CPU*t.CPU + e2.GB*t.GB}
			if e2.SpotCPU > 0 {
				p.Spot = e2.SpotCPU*t.CPU + e2.SpotGB*t.GB
			}
			setMap(b.Types, r, t.Name, p)
		}
	}
	// Local SSD and disks.
	for k, m := range c.vals {
		f := strings.SplitN(k, " ", 3)
		switch f[0] {
		case "lssd":
			for r, s := range m {
				p := b.LocalSSD[r][f[2]]
				if f[1] == "true" {
					p.Spot = s.price
				} else {
					p.OnDemand = s.price
				}
				setMap(b.LocalSSD, r, f[2], p)
			}
		case "disk":
			for r, s := range m {
				setMap(b.Disks, r, f[1], s.price)
			}
		}
	}
	// Cloud Run.
	for _, r := range c.regions("run ") {
		rr := RunRate{
			InstanceCPU: c.get("run ins CPU", r), InstanceGB: c.get("run ins Memory", r),
			JobCPU: c.get("run job false CPU", r), JobGB: c.get("run job false Memory", r),
			DelayedJobCPU: c.get("run job true CPU", r), DelayedJobGB: c.get("run job true Memory", r),
		}
		if v := c.get("run req CPU false", r); v > 0 {
			rr.Tier, rr.RequestCPU, rr.RequestGB = 1, v, c.get("run req Memory false", r)
		} else if v := c.get("run req CPU true", r); v > 0 {
			rr.Tier, rr.RequestCPU, rr.RequestGB = 2, v, c.get("run req Memory true", r)
		}
		b.Run[r] = rr
	}
	slices.Sort(c.notes)
	b.Notes = append(b.Notes, slices.Compact(c.notes)...)
	sort.Strings(b.Notes)
	return b
}

// round9 rounds to 9 decimal places: a monthly price / 730 has no exact
// hourly value.
func round9(v float64) float64 { return math.Round(v*1e9) / 1e9 }

func setMap[V any](m map[string]map[string]V, a, k string, v V) {
	if m[a] == nil {
		m[a] = map[string]V{}
	}
	m[a][k] = v
}

// Regions returns the sorted keys of a region map.
func Regions[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
