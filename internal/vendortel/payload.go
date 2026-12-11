// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package vendortel is the vendor telemetry client of the controller
// (docs/telemetry.md, Part B of docs/design/events-telemetry-license.md).
//
// Once a day, at a random time, the janitor sends one summary of the
// previous UTC day to the JobVM telemetry server (POST /v1/telemetry).
// The summary has counts only. It never has a repository, organization,
// workflow, job or user name, a job ID, a log line, an IP address, a
// project ID or a cost amount.
//
// Rules:
//   - Nothing runs on the job path. The event hook (Aggregator.Observe)
//     only adds to counters in memory. The janitor writes them to the
//     state store and sends the summary.
//   - The opt-out (Terraform vendor_telemetry = false, env
//     JOBVM_VENDOR_TELEMETRY=off or JOBVM_TELEMETRY=off) stops all sends.
//   - The payload has exactly the fields that the server accepts
//     (jobvm-licensing docs/api.md). Validate checks the same rules as the
//     server.
//   - The controller keeps the last HistorySize payloads that it sent in
//     the state store. "jobvm telemetry show" prints the next payload, and
//     the console shows the history.
package vendortel

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
)

// Family is the job count of one machine family.
type Family struct {
	Spot     int64 `json:"spot"`
	OnDemand int64 `json:"on_demand"`
}

// Traffic is the outbound traffic of one host: bytes and TCP connections
// (schema v1.1).
type Traffic struct {
	Bytes       int64 `json:"bytes"`
	Connections int64 `json:"connections"`
}

// Payload is the body of POST /v1/telemetry. The fields and their order
// are the server schema. The server refuses an extra field.
type Payload struct {
	InstallID string `json:"install_id"`
	// Licensed tells that the install has a license ID. The payload never
	// has the license ID: it is a credential, and the server keeps the
	// payloads in an archive (E14). The server finds the license of an
	// install from its lease. An older controller sends "license_id";
	// the server accepts both and stores only this flag.
	Licensed    bool                        `json:"licensed"`
	Version     string                      `json:"version"`
	Provider    string                      `json:"provider"`
	RegionCount int64                       `json:"region_count"`
	RuntimeSet  string                      `json:"runtime_set"`
	JobsDay     int64                       `json:"jobs_day"`
	JobsMonth   int64                       `json:"jobs_month"`
	Events      map[string]map[string]int64 `json:"events"`
	LaunchP50MS int64                       `json:"launch_p50_ms"`
	LaunchP95MS int64                       `json:"launch_p95_ms"`
	Families    map[string]Family           `json:"families"`

	// Schema v1.1 (optional fields, server 0.2.0 and later).
	// ShareHosts is true only with the opt-in telemetry_share_hosts. The
	// server refuses egress_hosts without "share_hosts": true.
	ShareHosts bool `json:"share_hosts,omitempty"`
	// EgressHosts is the full outbound host list, only with ShareHosts:
	// at most MaxEgressHosts keys, the largest by bytes. Fit drops the
	// smallest entries until the body fits MaxBodyBytes.
	EgressHosts map[string]Traffic `json:"egress_hosts,omitempty"`

	// Schema v1.2 (optional fields, server 0.3.0 and later; v12.go).
	// TimelineP50MS and TimelineP95MS: the median and the 95th percentile
	// of each phase of the start timeline that day (job.timeline).
	TimelineP50MS map[string]int64 `json:"timeline_p50_ms,omitempty"`
	TimelineP95MS map[string]int64 `json:"timeline_p95_ms,omitempty"`
	// Cache has the cache totals per cache type.
	Cache map[string]CacheTotals `json:"cache,omitempty"`
	// Doctor has the results of the daily doctor run: check ID: status:
	// count.
	Doctor map[string]map[string]int64 `json:"doctor,omitempty"`
	// UptimeS is the uptime of the controller instance that sends.
	UptimeS int64 `json:"uptime_s,omitempty"`
	// CrashReports is true only with the opt-in vendor_crash_reports.
	// Crashes are the recovered panic stacks of the day, only with it.
	CrashReports bool    `json:"crash_reports,omitempty"`
	Crashes      []Crash `json:"crashes,omitempty"`

	// Schema v1.3 (optional fields; v13.go and
	// docs/design/capacity-signal.md). The server must accept them first.
	// FamilySizes has the VM launches per machine family and vCPU size
	// (family: size: spot and on-demand counts).
	FamilySizes map[string]map[string]Family `json:"family_sizes,omitempty"`
	// Capacity has the capacity outcomes per region and machine family
	// (region: family: spot and on-demand: outcome: count).
	Capacity map[string]map[string]CapacityModes `json:"capacity,omitempty"`
}

// The limits and the patterns of the server (jobvm-licensing src/validate.ts).
const (
	MaxBodyBytes = 16384
	MaxCount     = 1_000_000_000
	MaxRegions   = 1000
	MaxEvents    = 100
	MaxReasons   = 50
	MaxFamilies  = 64
	// Schema v1.1.
	MaxEgressHosts = 200
	MaxBytes       = 1_000_000_000_000_000
)

var (
	uuidRE       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	licenseIDRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	versionRE    = regexp.MustCompile(`^[0-9A-Za-z.+-]{1,32}$`)
	providerRE   = regexp.MustCompile(`^[a-z0-9-]{1,16}$`)
	runtimeSetRE = regexp.MustCompile(`^[a-z_]{1,16}(,[a-z_]{1,16}){0,7}$`)
	eventRE      = regexp.MustCompile(`^[a-z_]{1,32}(\.[a-z_]{1,32}){0,2}$`)
	reasonRE     = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
	familyRE     = regexp.MustCompile(`^[a-z0-9-]{1,16}$`)
	hostRE       = regexp.MustCompile(`^[a-z0-9.-]{1,253}$`)
)

// ValidInstallID tells if s is a lowercase UUID (the server rule).
func ValidInstallID(s string) bool { return uuidRE.MatchString(s) }

// ValidLicenseID tells if s is a license ID that the server accepts.
func ValidLicenseID(s string) bool { return licenseIDRE.MatchString(s) }

func count(name string, v, max int64) error {
	if v < 0 || v > max {
		return fmt.Errorf("vendortel: %s %d is out of range", name, v)
	}
	return nil
}

// Validate checks the payload with the rules of the server. A payload
// that fails here is never sent.
func (p Payload) Validate() error {
	var errs []error
	if !uuidRE.MatchString(p.InstallID) {
		errs = append(errs, errors.New("vendortel: install_id is not a lowercase UUID"))
	}
	if !versionRE.MatchString(p.Version) {
		errs = append(errs, errors.New("vendortel: bad version"))
	}
	if !providerRE.MatchString(p.Provider) {
		errs = append(errs, errors.New("vendortel: bad provider"))
	}
	if !runtimeSetRE.MatchString(p.RuntimeSet) {
		errs = append(errs, errors.New("vendortel: bad runtime_set"))
	}
	errs = append(errs, count("region_count", p.RegionCount, MaxRegions), count("jobs_day", p.JobsDay, MaxCount),
		count("jobs_month", p.JobsMonth, MaxCount), count("launch_p50_ms", p.LaunchP50MS, MaxCount),
		count("launch_p95_ms", p.LaunchP95MS, MaxCount))
	if p.Events == nil || p.Families == nil {
		errs = append(errs, errors.New("vendortel: events and families must be objects, not null"))
	}
	if len(p.Events) > MaxEvents {
		errs = append(errs, errors.New("vendortel: too many events"))
	}
	for e, rs := range p.Events {
		if !eventRE.MatchString(e) {
			errs = append(errs, fmt.Errorf("vendortel: bad event name %q", e))
		}
		if rs == nil || len(rs) > MaxReasons {
			errs = append(errs, fmt.Errorf("vendortel: bad reasons of %q", e))
		}
		for r, n := range rs {
			if !reasonRE.MatchString(r) {
				errs = append(errs, fmt.Errorf("vendortel: bad reason %q", r))
			}
			errs = append(errs, count("event count", n, MaxCount))
		}
	}
	if len(p.Families) > MaxFamilies {
		errs = append(errs, errors.New("vendortel: too many families"))
	}
	for f, c := range p.Families {
		if !familyRE.MatchString(f) {
			errs = append(errs, fmt.Errorf("vendortel: bad family %q", f))
		}
		errs = append(errs, count("spot", c.Spot, MaxCount), count("on_demand", c.OnDemand, MaxCount))
	}
	if len(p.EgressHosts) > 0 && !p.ShareHosts {
		errs = append(errs, errors.New("vendortel: egress_hosts without share_hosts"))
	}
	if len(p.EgressHosts) > MaxEgressHosts {
		errs = append(errs, errors.New("vendortel: too many egress_hosts"))
	}
	for h, tr := range p.EgressHosts {
		if !hostRE.MatchString(h) {
			errs = append(errs, fmt.Errorf("vendortel: bad egress host %q", h))
		}
		errs = append(errs, count("bytes", tr.Bytes, MaxBytes), count("connections", tr.Connections, MaxCount))
	}
	errs = append(errs, p.validateV12()...)
	errs = append(errs, p.validateV13()...)
	if err := errors.Join(errs...); err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if len(b) > MaxBodyBytes {
		return fmt.Errorf("vendortel: the payload has %d bytes; the limit is %d", len(b), MaxBodyBytes)
	}
	return nil
}

// Fit returns the payload with at most MaxEgressHosts egress_hosts (the
// largest by bytes) and a body of at most MaxBodyBytes: it drops the
// egress_hosts entries with the smallest bytes until the body fits
// (jobvm-licensing docs/api.md, schema v1.1). Without ShareHosts it
// drops all egress_hosts. When the body is still too large, it drops the
// crash stacks with the smallest count (schema v1.2). When the body is
// still too large, it drops family_sizes and then capacity (schema v1.3).
// Other fields stay as they are.
func (p Payload) Fit() Payload {
	q := p.fitHosts()
	for len(q.Crashes) > 0 && bodySize(q) > MaxBodyBytes {
		q.Crashes = q.Crashes[:len(q.Crashes)-1] // the list has the largest count first
	}
	if len(q.Crashes) == 0 {
		q.Crashes = nil
	}
	if q.FamilySizes != nil && bodySize(q) > MaxBodyBytes {
		q.FamilySizes = nil
	}
	if q.Capacity != nil && bodySize(q) > MaxBodyBytes {
		q.Capacity = nil
	}
	return q
}

func bodySize(p Payload) int {
	b, err := json.Marshal(p)
	if err != nil {
		return math.MaxInt
	}
	return len(b)
}

func (p Payload) fitHosts() Payload {
	if !p.ShareHosts || len(p.EgressHosts) == 0 {
		p.EgressHosts = nil
		return p
	}
	hosts := make([]string, 0, len(p.EgressHosts))
	for h := range p.EgressHosts {
		hosts = append(hosts, h)
	}
	// The largest first; the same bytes: the name, for a stable result.
	sort.Slice(hosts, func(i, j int) bool {
		a, b := p.EgressHosts[hosts[i]], p.EgressHosts[hosts[j]]
		if a.Bytes != b.Bytes {
			return a.Bytes > b.Bytes
		}
		return hosts[i] < hosts[j]
	})
	hosts = hosts[:min(len(hosts), MaxEgressHosts)]
	orig := p.EgressHosts
	keep := func(n int) Payload {
		q := p
		q.EgressHosts = make(map[string]Traffic, n)
		for _, h := range hosts[:n] {
			q.EgressHosts[h] = orig[h]
		}
		if n == 0 {
			q.EgressHosts = nil
		}
		return q
	}
	size := bodySize
	// The largest n that fits: the size grows with n, so search.
	lo, hi := 0, len(hosts)
	if size(keep(hi)) <= MaxBodyBytes {
		return keep(hi)
	}
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if size(keep(mid)) <= MaxBodyBytes {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return keep(lo)
}

// Body returns the JSON body of the payload (the exact bytes that the
// controller sends).
func (p Payload) Body() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(p)
}

// machineFamilyRE is the form of a cloud machine family (e2, n2d, c4a,
// t2a): a short name, never a free text.
var machineFamilyRE = regexp.MustCompile(`^[a-z][a-z0-9]{0,7}$`)

var versionUnsafe = regexp.MustCompile(`[^0-9A-Za-z.+-]+`)

// CleanVersion makes a version string that the server accepts.
func CleanVersion(v string) string {
	v = versionUnsafe.ReplaceAllString(strings.TrimSpace(v), "-")
	if len(v) > 32 {
		v = v[:32]
	}
	if v == "" {
		return "dev"
	}
	return v
}

// CleanProvider makes a provider name that the server accepts: the name,
// or "other".
func CleanProvider(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	if !providerRE.MatchString(p) {
		return "other"
	}
	return p
}

// FamilyOf returns the machine family of a machine type: the part before
// the first "-" (n2d-standard-2: n2d). A part that is not a short family
// name gives "other". An empty machine type gives "".
func FamilyOf(machineType string) string {
	mt := strings.ToLower(strings.TrimSpace(machineType))
	if mt == "" {
		return ""
	}
	if i := strings.LastIndex(mt, "/"); i >= 0 { // a full URL or zone path
		mt = mt[i+1:]
	}
	f, _, _ := strings.Cut(mt, "-")
	if !machineFamilyRE.MatchString(f) {
		return "other"
	}
	return f
}
