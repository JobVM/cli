// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

// Schema v1.3 (step 1 of docs/design/capacity-signal.md): the VM launches
// per machine family and vCPU size (family_sizes), and the capacity
// outcomes per region, machine family and spot or on-demand (capacity).
// The server must accept these optional fields first (jobvm-licensing
// src/validate.ts). An older server refuses them with bad_request; the
// manager then sends the v1.2 form of the same day (Payload.V12).
//
// The fields have counts, public GCP region names, machine family names
// and vCPU counts only. They never have a zone, a VM, a job or a time.

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/jobvm/cli/internal/carbon"
	"github.com/jobvm/cli/internal/events"
)

// The capacity outcomes (a fixed list). A change of the list is a change
// of the disclosure: change the server and docs/telemetry.md too.
const (
	OutcomeOK                  = "ok"
	OutcomeNoCapacity          = "no_capacity"
	OutcomeNotOffered          = "not_offered"
	OutcomeQuota               = "quota"
	OutcomePreempted           = "preempted"
	OutcomeFallbackOtherZone   = "fallback_other_zone"
	OutcomeFallbackOnDemand    = "fallback_on_demand"
	OutcomeFallbackOtherRegion = "fallback_other_region"
)

// CapacityOutcomes is the fixed list of the capacity outcomes.
var CapacityOutcomes = []string{OutcomeOK, OutcomeNoCapacity, OutcomeNotOffered, OutcomeQuota, OutcomePreempted,
	OutcomeFallbackOtherZone, OutcomeFallbackOnDemand, OutcomeFallbackOtherRegion}

// The limits of schema v1.3.
const (
	// MaxSizeCells is the maximum number of (family, size) cells in
	// family_sizes. Build keeps the cells with the most launches.
	MaxSizeCells = 64
	// MaxCapacityCells is the maximum number of (region, family) cells in
	// capacity. Build keeps the cells with the largest outcome sum.
	MaxCapacityCells = 32
	// SizeShared is the size key of a shared-core machine type (e2-micro,
	// e2-small, e2-medium, f1-micro, g1-small).
	SizeShared = "shared"
	// RegionOther is the region key when the region is not a known public
	// GCP region (for example a home lab zone name).
	RegionOther = "other"
)

var (
	// sizeKeyRE: a vCPU count (1 to 9999), "shared" or "other".
	sizeKeyRE = regexp.MustCompile(`^([1-9][0-9]{0,3}|shared|other)$`)
	// regionKeyRE: the form of a public GCP region, or "other".
	regionKeyRE = regexp.MustCompile(`^([a-z]{2,12}-[a-z]{2,12}[0-9]{1,2}|other)$`)
)

// CapacityModes are the outcome counts of one region and family, spot and
// on-demand. An empty mode is not in the JSON.
type CapacityModes struct {
	Spot     map[string]int64 `json:"spot,omitempty"`
	OnDemand map[string]int64 `json:"on_demand,omitempty"`
}

func (c CapacityModes) total() int64 {
	var n int64
	for _, m := range []map[string]int64{c.Spot, c.OnDemand} {
		for _, v := range m {
			n += max(v, 0)
		}
	}
	return n
}

func addCounts(dst *map[string]int64, src map[string]int64) {
	for k, v := range src {
		if *dst == nil {
			*dst = map[string]int64{}
		}
		(*dst)[k] += v
	}
}

func (c *CapacityModes) add(o CapacityModes) {
	addCounts(&c.Spot, o.Spot)
	addCounts(&c.OnDemand, o.OnDemand)
}

// SizeOf returns the size key of a machine type: the vCPU count of the
// name ("n2d-standard-4": "4", "n2d-custom-6-12288": "6",
// "custom-2-4096": "2"), SizeShared for a shared-core type, or "other"
// when the name does not tell the vCPU count. "" for an empty name.
func SizeOf(machineType string) string {
	mt := strings.ToLower(strings.TrimSpace(machineType))
	if mt == "" {
		return ""
	}
	if i := strings.LastIndex(mt, "/"); i >= 0 { // a full URL or zone path
		mt = mt[i+1:]
	}
	switch mt {
	case "e2-micro", "e2-small", "e2-medium", "f1-micro", "g1-small":
		return SizeShared
	}
	parts := strings.Split(mt, "-")
	idx := 2 // family-shape-N[-suffix], family-custom-N-MB
	if parts[0] == "custom" {
		idx = 1 // custom-N-MB (n1)
	}
	if len(parts) <= idx {
		return "other"
	}
	n, err := strconv.Atoi(parts[idx])
	if err != nil || n < 1 || n > 9999 {
		return "other"
	}
	return strconv.Itoa(n)
}

// RegionKeyOf returns the region key of a zone: the region when it is a
// known public GCP region (the region list of internal/carbon), else
// RegionOther. A zone name of another provider never leaves the install.
func RegionKeyOf(zone string) string {
	r := carbon.RegionOf(strings.ToLower(strings.TrimSpace(zone)))
	if _, ok := carbon.GridOf(r); ok && regionKeyRE.MatchString(r) {
		return r
	}
	return RegionOther
}

// regionKeyOfRegion returns the region key of a region name.
func regionKeyOfRegion(region string) string {
	r := strings.ToLower(strings.TrimSpace(region))
	if _, ok := carbon.GridOf(r); ok && regionKeyRE.MatchString(r) {
		return r
	}
	return RegionOther
}

// capacityOutcome maps an event to a capacity outcome and its mode (spot
// or not). ok is false for an event that is not a capacity outcome.
func capacityOutcome(ev events.Event) (outcome string, spot, ok bool) {
	spot = ev.Spot == "true"
	switch ev.Name {
	case events.LaunchDone:
		if slices.Contains(launchRuntimes, ev.Reason) {
			return OutcomeOK, spot, true
		}
	case events.LaunchFail:
		switch ev.Reason {
		case events.NoCapacity:
			return OutcomeNoCapacity, spot, true
		case events.NotOffered:
			return OutcomeNotOffered, spot, true
		case events.Quota:
			return OutcomeQuota, spot, true
		}
	case events.LaunchFallback:
		// The mode of the first choice: that choice had no VM. The
		// family is the one of the VM that the launch got.
		if b, isBool := ev.Details["first_spot"].(bool); isBool {
			spot = b
		}
		switch ev.Reason {
		case events.OtherZone:
			return OutcomeFallbackOtherZone, spot, true
		case events.OnDemand:
			return OutcomeFallbackOnDemand, spot, true
		case events.OtherRegion:
			return OutcomeFallbackOtherRegion, spot, true
		}
	case events.VMPreempted:
		return OutcomePreempted, true, true // only a spot VM is preempted
	case events.JobRelaunch:
		if ev.Reason == events.Preempted {
			return OutcomePreempted, true, true
		}
	}
	return "", false, false
}

// observeV13 adds the v1.3 counts of one event to one: the size cell of a
// VM launch, and the capacity outcome. It reads the event name, the
// reason, the machine type, the spot flag, the zone (for the region only)
// and, for launch.fallback, the flag details.first_spot; for an event
// without a zone, details.region.
func observeV13(one *Day, ev events.Event) {
	f := FamilyOf(ev.MachineType)
	if f == "" {
		return
	}
	if ev.Name == events.LaunchDone && slices.Contains(launchRuntimes, ev.Reason) {
		c := Family{}
		if ev.Spot == "true" {
			c.Spot = 1
		} else {
			c.OnDemand = 1
		}
		one.Sizes = map[string]map[string]Family{f: {SizeOf(ev.MachineType): c}}
	}
	outcome, spot, ok := capacityOutcome(ev)
	if !ok {
		return
	}
	region := RegionOther
	if ev.Zone != "" {
		region = RegionKeyOf(ev.Zone)
	} else if r, isStr := ev.Details["region"].(string); isStr {
		region = regionKeyOfRegion(r)
	}
	m := CapacityModes{}
	if spot {
		m.Spot = map[string]int64{outcome: 1}
	} else {
		m.OnDemand = map[string]int64{outcome: 1}
	}
	one.Capacity = map[string]map[string]CapacityModes{region: {f: m}}
}

// addV13 adds the v1.3 counts of o to d.
func (d *Day) addV13(o *Day) {
	for f, sz := range o.Sizes {
		if d.Sizes == nil {
			d.Sizes = map[string]map[string]Family{}
		}
		if d.Sizes[f] == nil {
			d.Sizes[f] = map[string]Family{}
		}
		for s, c := range sz {
			cur := d.Sizes[f][s]
			cur.Spot += c.Spot
			cur.OnDemand += c.OnDemand
			d.Sizes[f][s] = cur
		}
	}
	for r, fams := range o.Capacity {
		if d.Capacity == nil {
			d.Capacity = map[string]map[string]CapacityModes{}
		}
		if d.Capacity[r] == nil {
			d.Capacity[r] = map[string]CapacityModes{}
		}
		for f, m := range fams {
			cur := d.Capacity[r][f]
			cur.add(m)
			d.Capacity[r][f] = cur
		}
	}
}

// HasV13 tells if the payload has a field of schema v1.3.
func (p Payload) HasV13() bool { return len(p.FamilySizes) > 0 || len(p.Capacity) > 0 }

// V12 returns the payload without the fields of schema v1.3: the payload
// for a server that does not accept v1.3.
func (p Payload) V12() Payload {
	p.FamilySizes, p.Capacity = nil, nil
	return p
}

// Schema returns the schema version that the payload needs: "1.3", "1.2"
// or "1.1".
func (p Payload) Schema() string {
	switch {
	case p.HasV13():
		return "1.3"
	case p.HasV12():
		return "1.2"
	}
	return "1.1"
}

// validFamilyKey tells if f is a family key that the server accepts.
func validFamilyKey(f string) bool { return familyRE.MatchString(f) }

// buildFamily tells if Build sends the family name f: a short family
// name (FamilyOf) or "other".
func buildFamily(f string) bool {
	return (machineFamilyRE.MatchString(f) || f == "other") && validFamilyKey(f)
}

// cleanOutcomes returns the counts of the fixed outcomes, clamped; nil
// when none is above 0.
func cleanOutcomes(m map[string]int64) map[string]int64 {
	var out map[string]int64
	for _, o := range CapacityOutcomes {
		if n := m[o]; n > 0 {
			if out == nil {
				out = map[string]int64{}
			}
			out[o] = clamp(n, MaxCount)
		}
	}
	return out
}

// buildV13 adds the v1.3 fields of the day to p.
func buildV13(p *Payload, in Input) {
	type cell struct {
		a, b string
		n    int64
	}
	byTotal := func(cs []cell) {
		sort.Slice(cs, func(i, j int) bool {
			if cs[i].n != cs[j].n {
				return cs[i].n > cs[j].n
			}
			if cs[i].a != cs[j].a {
				return cs[i].a < cs[j].a
			}
			return cs[i].b < cs[j].b
		})
	}
	var sizes []cell
	for f, sz := range in.Day.Sizes {
		if !buildFamily(f) {
			continue
		}
		for s, c := range sz {
			if n := max(c.Spot, 0) + max(c.OnDemand, 0); n > 0 && sizeKeyRE.MatchString(s) {
				sizes = append(sizes, cell{f, s, n})
			}
		}
	}
	byTotal(sizes)
	for i, c := range sizes {
		if i >= MaxSizeCells {
			break
		}
		if p.FamilySizes == nil {
			p.FamilySizes = map[string]map[string]Family{}
		}
		if p.FamilySizes[c.a] == nil {
			p.FamilySizes[c.a] = map[string]Family{}
		}
		v := in.Day.Sizes[c.a][c.b]
		p.FamilySizes[c.a][c.b] = Family{Spot: clamp(v.Spot, MaxCount), OnDemand: clamp(v.OnDemand, MaxCount)}
	}
	var caps []cell
	for r, fams := range in.Day.Capacity {
		if !regionKeyRE.MatchString(r) {
			continue
		}
		for f, m := range fams {
			if !buildFamily(f) {
				continue
			}
			clean := CapacityModes{Spot: cleanOutcomes(m.Spot), OnDemand: cleanOutcomes(m.OnDemand)}
			if n := clean.total(); n > 0 {
				caps = append(caps, cell{r, f, n})
			}
		}
	}
	byTotal(caps)
	for i, c := range caps {
		if i >= MaxCapacityCells {
			break
		}
		if p.Capacity == nil {
			p.Capacity = map[string]map[string]CapacityModes{}
		}
		if p.Capacity[c.a] == nil {
			p.Capacity[c.a] = map[string]CapacityModes{}
		}
		m := in.Day.Capacity[c.a][c.b]
		p.Capacity[c.a][c.b] = CapacityModes{Spot: cleanOutcomes(m.Spot), OnDemand: cleanOutcomes(m.OnDemand)}
	}
}

// validateV13 checks the v1.3 fields with the rules that the server must
// have (docs/design/capacity-signal.md, "What the server must accept").
func (p Payload) validateV13() []error {
	var errs []error
	cells := 0
	for f, sz := range p.FamilySizes {
		if !validFamilyKey(f) {
			errs = append(errs, fmt.Errorf("vendortel: bad family_sizes family %q", f))
		}
		if len(sz) == 0 {
			errs = append(errs, fmt.Errorf("vendortel: family_sizes %q has no size", f))
		}
		for s, c := range sz {
			cells++
			if !sizeKeyRE.MatchString(s) {
				errs = append(errs, fmt.Errorf("vendortel: bad family_sizes size %q", s))
			}
			errs = append(errs, count("spot", c.Spot, MaxCount), count("on_demand", c.OnDemand, MaxCount))
		}
	}
	if cells > MaxSizeCells {
		errs = append(errs, errors.New("vendortel: too many family_sizes cells"))
	}
	cells = 0
	for r, fams := range p.Capacity {
		if !regionKeyRE.MatchString(r) {
			errs = append(errs, fmt.Errorf("vendortel: bad capacity region %q", r))
		}
		if len(fams) == 0 {
			errs = append(errs, fmt.Errorf("vendortel: capacity region %q has no family", r))
		}
		for f, m := range fams {
			cells++
			if !validFamilyKey(f) {
				errs = append(errs, fmt.Errorf("vendortel: bad capacity family %q", f))
			}
			if len(m.Spot) == 0 && len(m.OnDemand) == 0 {
				errs = append(errs, fmt.Errorf("vendortel: capacity %s/%s has no outcome", r, f))
			}
			for _, om := range []map[string]int64{m.Spot, m.OnDemand} {
				for o, n := range om {
					if !slices.Contains(CapacityOutcomes, o) {
						errs = append(errs, fmt.Errorf("vendortel: bad capacity outcome %q", o))
					}
					errs = append(errs, count("capacity count", n, MaxCount))
				}
			}
		}
	}
	if cells > MaxCapacityCells {
		errs = append(errs, errors.New("vendortel: too many capacity cells"))
	}
	return errs
}
