// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

// Schema v1.2 (server 0.3.0 and later, jobvm-licensing docs/api.md):
// the start timeline percentiles per phase (C1), the cache totals per
// cache type (C6), the doctor results per check ID and status (C8), the
// controller uptime, and the opt-in crash reports. The failure classes
// (C4) need no new field: they are in events (job.failure, job.timeline).

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jobvm/cli/internal/jobend"
)

// CacheTotals are the cache counts of one cache type for one day.
type CacheTotals struct {
	Lookups       int64 `json:"lookups"`
	Hits          int64 `json:"hits"`
	BytesRestored int64 `json:"bytes_restored"`
	BytesSaved    int64 `json:"bytes_saved"`
}

func (c *CacheTotals) add(o CacheTotals) {
	c.Lookups += o.Lookups
	c.Hits += o.Hits
	c.BytesRestored += o.BytesRestored
	c.BytesSaved += o.BytesSaved
}

// Crash is one recovered panic stack (opt-in vendor_crash_reports). Each
// frame is "<function> <file>:<line>". It has no value, no argument and no
// panic message.
type Crash struct {
	Count  int64    `json:"count"`
	Frames []string `json:"frames"`
}

// The fixed lists and the limits of schema v1.2. A change of a list is a
// change of the disclosure: change the server (src/validate.ts) too.
var (
	// TimelinePhases are the phases of the start timeline (internal/jobend).
	TimelinePhases = jobend.Phases
	// CacheTypes are the cache types of the cache totals.
	CacheTypes = []string{"actions", "git", "bazel", "gradle", "turbo", "nx", "sccache", "go", "sticky"}
	// DoctorStatuses are the results of a doctor check in the payload.
	DoctorStatuses = []string{"pass", "warn", "fail", "skip"}
)

const (
	MaxDoctorChecks = 64
	MaxDoctorCount  = 1000
	MaxCrashes      = 3
	MaxFrames       = 16
	MaxUptimeS      = 1_000_000_000
)

var (
	checkIDRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,15}(\.[a-z0-9][a-z0-9-]{0,47}){1,2}$`)
	frameRE   = regexp.MustCompile(`^[A-Za-z0-9_.*()\[\]/@+-]{1,200} [A-Za-z0-9_./@+-]{1,200}\.(go|s):[0-9]{1,6}$`)
)

// HasV12 tells if the payload has a field of schema v1.2.
func (p Payload) HasV12() bool {
	return len(p.TimelineP50MS) > 0 || len(p.TimelineP95MS) > 0 || len(p.Cache) > 0 || len(p.Doctor) > 0 ||
		p.UptimeS > 0 || p.CrashReports || len(p.Crashes) > 0
}

// V11 returns the payload without the fields of schema v1.2 and v1.3: the
// payload for a server older than 0.3.0.
func (p Payload) V11() Payload {
	p = p.V12()
	p.TimelineP50MS, p.TimelineP95MS, p.Cache, p.Doctor = nil, nil, nil, nil
	p.UptimeS, p.CrashReports, p.Crashes = 0, false, nil
	return p
}

// validateV12 checks the v1.2 fields with the rules of the server.
func (p Payload) validateV12() []error {
	var errs []error
	phases := func(name string, m map[string]int64) {
		for k, v := range m {
			if !slices.Contains(TimelinePhases, k) {
				errs = append(errs, fmt.Errorf("vendortel: bad %s key %q", name, k))
			}
			errs = append(errs, count(name, v, MaxCount))
		}
	}
	phases("timeline_p50_ms", p.TimelineP50MS)
	phases("timeline_p95_ms", p.TimelineP95MS)
	if len(p.TimelineP95MS) > 0 {
		a, b := keys(p.TimelineP50MS), keys(p.TimelineP95MS)
		if !slices.Equal(a, b) {
			errs = append(errs, errors.New("vendortel: timeline_p95_ms needs timeline_p50_ms with the same keys"))
		}
	}
	for k, c := range p.Cache {
		if !slices.Contains(CacheTypes, k) {
			errs = append(errs, fmt.Errorf("vendortel: bad cache type %q", k))
		}
		errs = append(errs, count("lookups", c.Lookups, MaxCount), count("hits", c.Hits, MaxCount),
			count("bytes_restored", c.BytesRestored, MaxBytes), count("bytes_saved", c.BytesSaved, MaxBytes))
		if c.Hits > c.Lookups {
			errs = append(errs, fmt.Errorf("vendortel: cache %s has more hits than lookups", k))
		}
	}
	if len(p.Doctor) > MaxDoctorChecks {
		errs = append(errs, errors.New("vendortel: too many doctor checks"))
	}
	for id, st := range p.Doctor {
		if !checkIDRE.MatchString(id) {
			errs = append(errs, fmt.Errorf("vendortel: bad doctor check ID %q", id))
		}
		if len(st) == 0 {
			errs = append(errs, fmt.Errorf("vendortel: doctor check %q has no status", id))
		}
		for s, n := range st {
			if !slices.Contains(DoctorStatuses, s) {
				errs = append(errs, fmt.Errorf("vendortel: bad doctor status %q", s))
			}
			errs = append(errs, count("doctor count", n, MaxDoctorCount))
		}
	}
	errs = append(errs, count("uptime_s", p.UptimeS, MaxUptimeS))
	if len(p.Crashes) > 0 && !p.CrashReports {
		errs = append(errs, errors.New("vendortel: crashes without crash_reports"))
	}
	if len(p.Crashes) > MaxCrashes {
		errs = append(errs, errors.New("vendortel: too many crashes"))
	}
	for _, c := range p.Crashes {
		if c.Count < 1 || c.Count > MaxCount || len(c.Frames) < 1 || len(c.Frames) > MaxFrames {
			errs = append(errs, errors.New("vendortel: bad crash"))
		}
		for _, f := range c.Frames {
			if !frameRE.MatchString(f) {
				errs = append(errs, fmt.Errorf("vendortel: bad crash frame %q", f))
			}
		}
	}
	return errs
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// buildV12 adds the v1.2 fields of the day to p.
func buildV12(p *Payload, in Input) {
	for _, ph := range TimelinePhases {
		h := in.Day.Phases[ph]
		if histCount(h) == 0 {
			continue
		}
		if p.TimelineP50MS == nil {
			p.TimelineP50MS, p.TimelineP95MS = map[string]int64{}, map[string]int64{}
		}
		p.TimelineP50MS[ph] = clamp(quantile(h, 0.50), MaxCount)
		p.TimelineP95MS[ph] = clamp(quantile(h, 0.95), MaxCount)
	}
	for _, t := range CacheTypes {
		c, ok := in.Day.Cache[t]
		if !ok || c.Lookups <= 0 && c.BytesSaved <= 0 {
			continue
		}
		if p.Cache == nil {
			p.Cache = map[string]CacheTotals{}
		}
		c.Lookups = clamp(c.Lookups, MaxCount)
		c.Hits = clamp(min(c.Hits, c.Lookups), MaxCount)
		c.BytesRestored = clamp(c.BytesRestored, MaxBytes)
		c.BytesSaved = clamp(c.BytesSaved, MaxBytes)
		p.Cache[t] = c
	}
	ids := keys(in.Day.Doctor)
	for _, id := range ids {
		if !checkIDRE.MatchString(id) || len(p.Doctor) >= MaxDoctorChecks {
			continue
		}
		out := map[string]int64{}
		for _, s := range DoctorStatuses {
			if n := in.Day.Doctor[id][s]; n > 0 {
				out[s] = clamp(n, MaxDoctorCount)
			}
		}
		if len(out) == 0 {
			continue
		}
		if p.Doctor == nil {
			p.Doctor = map[string]map[string]int64{}
		}
		p.Doctor[id] = out
	}
	p.UptimeS = clamp(in.UptimeS, MaxUptimeS)
	if in.Facts.CrashReports {
		p.CrashReports = true
		cs := slices.Clone(in.Day.Crashes)
		sort.SliceStable(cs, func(i, j int) bool { return cs[i].Count > cs[j].Count })
		for _, c := range cs {
			if len(p.Crashes) >= MaxCrashes {
				break
			}
			var fr []string
			for _, f := range c.Frames {
				if frameRE.MatchString(f) && len(fr) < MaxFrames {
					fr = append(fr, f)
				}
			}
			if len(fr) > 0 && c.Count > 0 {
				p.Crashes = append(p.Crashes, Crash{Count: clamp(c.Count, MaxCount), Frames: fr})
			}
		}
	}
}

// phaseBucket is the histogram bucket of a phase time: -1 for 0 ms (the
// upper bound 0), else the launch time bucket.
func phaseBucket(ms int64) int {
	if ms <= 0 {
		return -1
	}
	return bucket(msDuration(ms))
}

// phasesOf reads the phases of a job.timeline event (details key
// jobend.DetailPhases): a map of phase name to milliseconds. Only names
// of the phase list count.
func phasesOf(d map[string]any) map[string]int64 {
	out := map[string]int64{}
	switch m := d[jobend.DetailPhases].(type) {
	case map[string]int64:
		for k, v := range m {
			if slices.Contains(TimelinePhases, k) && v >= 0 {
				out[k] = v
			}
		}
	case map[string]any:
		for k, v := range m {
			f, ok := v.(float64)
			if ok && slices.Contains(TimelinePhases, k) && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 && f <= float64(math.MaxInt64) {
				out[k] = int64(f)
			}
		}
	}
	return out
}

// stickyCache maps a sticky.op reason to a sticky cache lookup: an image
// or a snapshot restore is a hit; an empty disk or a fallback is a miss.
func stickyCache(reason string) (lookup, hit bool) {
	switch reason {
	case "restore_image", "restore_snapshot":
		return true, true
	case "restore_empty", "restore_fallback":
		return true, false
	}
	return false, false
}

// mergeCrash adds one stack to the list: the same frames add to the count.
// The list keeps at most maxStoredCrashes different stacks.
func mergeCrash(list []Crash, c Crash) []Crash {
	key := strings.Join(c.Frames, "\n")
	for i := range list {
		if strings.Join(list[i].Frames, "\n") == key {
			list[i].Count += c.Count
			return list
		}
	}
	if len(list) >= maxStoredCrashes {
		return list
	}
	return append(list, Crash{Count: c.Count, Frames: slices.Clone(c.Frames)})
}

const maxStoredCrashes = 10
