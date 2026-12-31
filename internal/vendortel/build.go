// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"sort"
	"strings"

	"github.com/jobvm/cli/internal/events"
)

// Facts are the install facts of the payload. The controller writes them
// to the state store at each tick, so "jobvm telemetry show" builds the
// same payload as the controller.
type Facts struct {
	Provider    string `json:"provider"`
	RegionCount int64  `json:"region_count"`
	Version     string `json:"version"`
	// LicenseID is the configured license ID (JOBVM_LICENSE_ID). Empty:
	// the license ID of the stored lease, or "" for a free install.
	LicenseID string `json:"license_id,omitempty"`
	// On tells if vendor telemetry is on. Off names the setting that
	// turned it off.
	On  bool   `json:"on"`
	Off string `json:"off,omitempty"`
	// ShareHosts is the opt-in telemetry_share_hosts (default false), for
	// design partners. With it the payload has "share_hosts": true, and it
	// can have the full outbound host list with byte counts (egress_hosts,
	// schema v1.1). Without it the payload has neither field.
	ShareHosts bool `json:"share_hosts,omitempty"`
	// CrashReports is the opt-in vendor_crash_reports (default false).
	// With it the payload has "crash_reports": true and the stacks of the
	// recovered panics of the day (function, file and line only).
	CrashReports bool `json:"crash_reports,omitempty"`
}

// Input is everything that a payload is made from.
type Input struct {
	Facts     Facts
	InstallID string // the install ID of the license state
	LicenseID string // the license ID of the current lease; "" for none
	JobsMonth int64  // the usage meter count of the month of the day
	Day       Day    // the stored summary of the day
	// EgressHosts is the outbound traffic per host name of the day. Build
	// uses it only with Facts.ShareHosts. The controller has no source
	// for it yet (docs/telemetry.md), so it is nil.
	EgressHosts map[string]Traffic
	// UptimeS is the uptime of the controller instance in seconds (0: not
	// known, for example in "jobvm telemetry show").
	UptimeS int64
}

// runtimeOrder is the order of the names in runtime_set.
var runtimeOrder = []events.Reason{events.RuntimeVM, events.RuntimePool, events.RuntimeServerless, events.RuntimeWorker}

// Build makes the payload of one day. It copies only counts and names
// from fixed lists. The result passes Validate when the install ID is
// valid.
func Build(in Input) Payload {
	p := Payload{
		InstallID:   in.InstallID,
		Version:     CleanVersion(in.Facts.Version),
		Provider:    CleanProvider(in.Facts.Provider),
		RegionCount: clamp(in.Facts.RegionCount, MaxRegions),
		JobsMonth:   clamp(in.JobsMonth, MaxCount),
		Events:      map[string]map[string]int64{},
		Families:    map[string]Family{},
		LaunchP50MS: clamp(in.Day.Quantile(0.50), MaxCount),
		LaunchP95MS: clamp(in.Day.Quantile(0.95), MaxCount),
	}
	p.Licensed = ValidLicenseID(in.Facts.LicenseID) || ValidLicenseID(in.LicenseID)
	// Events: only names and reasons of the catalog, the largest events
	// first when there are more than the server takes.
	type ev struct {
		name string
		n    int64
	}
	var evs []ev
	for name, rs := range in.Day.Events {
		if !events.Known(name) || !eventRE.MatchString(name) || strings.HasPrefix(name, "optimizer.") {
			// The optimizer events are not in the summary until the
			// operator decides (open decision 11 of
			// the design notes) and the server schema
			// has them.
			continue
		}
		var n int64
		for r, c := range rs {
			if events.Valid(events.Name(name), events.Reason(r)) && reasonRE.MatchString(r) && c > 0 {
				n += c
			}
		}
		if n > 0 {
			evs = append(evs, ev{name, n})
		}
	}
	sort.Slice(evs, func(i, j int) bool {
		if evs[i].n != evs[j].n {
			return evs[i].n > evs[j].n
		}
		return evs[i].name < evs[j].name
	})
	for i, e := range evs {
		if i >= MaxEvents {
			break
		}
		out := map[string]int64{}
		for r, c := range in.Day.Events[e.name] {
			if events.Valid(events.Name(e.name), events.Reason(r)) && reasonRE.MatchString(r) && c > 0 && len(out) < MaxReasons {
				out[r] = clamp(c, MaxCount)
			}
		}
		p.Events[e.name] = out
	}
	// jobs_day: the jobs that started on a runner of this install (the
	// usage meter rule, event runner.started).
	var jobs int64
	for _, c := range p.Events[string(events.RunnerStarted)] {
		jobs += c
	}
	p.JobsDay = clamp(jobs, MaxCount)
	// runtime_set: vm, and each other runtime with a launch or a job.
	set := []string{string(events.RuntimeVM)}
	for _, rt := range runtimeOrder[1:] {
		if p.Events[string(events.LaunchDone)][string(rt)] > 0 || p.Events[string(events.RunnerStarted)][string(rt)] > 0 {
			set = append(set, string(rt))
		}
	}
	p.RuntimeSet = strings.Join(set, ",")
	// Families: the largest first when there are more than the server takes.
	names := make([]string, 0, len(in.Day.Families))
	for f := range in.Day.Families {
		if machineFamilyRE.MatchString(f) || f == "other" {
			names = append(names, f)
		}
	}
	total := func(f string) int64 { c := in.Day.Families[f]; return c.Spot + c.OnDemand }
	sort.Slice(names, func(i, j int) bool {
		if total(names[i]) != total(names[j]) {
			return total(names[i]) > total(names[j])
		}
		return names[i] < names[j]
	})
	for i, f := range names {
		if i >= MaxFamilies {
			break
		}
		c := in.Day.Families[f]
		p.Families[f] = Family{Spot: clamp(c.Spot, MaxCount), OnDemand: clamp(c.OnDemand, MaxCount)}
	}
	// Schema v1.1: share_hosts and egress_hosts only with the opt-in.
	if in.Facts.ShareHosts {
		p.ShareHosts = true
		for h, tr := range in.EgressHosts {
			h = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
			if !hostRE.MatchString(h) {
				continue
			}
			if p.EgressHosts == nil {
				p.EgressHosts = map[string]Traffic{}
			}
			cur := p.EgressHosts[h]
			p.EgressHosts[h] = Traffic{Bytes: satAdd(cur.Bytes, tr.Bytes, MaxBytes), Connections: satAdd(cur.Connections, tr.Connections, MaxCount)}
		}
	}
	// Schema v1.2: the timeline percentiles, the cache totals, the doctor
	// results, the uptime and the opt-in crash reports.
	buildV12(&p, in)
	// Schema v1.3: the vCPU sizes and the capacity outcomes.
	buildV13(&p, in)
	return p.Fit()
}

func satAdd(a, b, hi int64) int64 {
	a, b = clamp(a, hi), clamp(b, hi)
	if a > hi-b {
		return hi
	}
	return a + b
}

func clamp(v, hi int64) int64 {
	return max(0, min(v, hi))
}
