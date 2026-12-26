// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The GCP part of the quota view of the launcher (internal/quotaview,
// docs/capacity-advice.md "Quota-aware launches"): the quota need of one
// launch option, the regional limits and usage, and the burst hint with
// its quota request. All API calls are read-only.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"path"
	"slices"
	"strings"
	"sync"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/machine"
	"github.com/jobvm/cli/providers/gcp/partial"
)

// preemptibleCPUs is the GCE quota of spot vCPUs. When a region has it
// (a limit above 0), a spot VM uses it instead of the family quota.
const preemptibleCPUs = "PREEMPTIBLE_CPUS"

// The Hyperdisk Balanced metrics of the view (docs/quotas.md, "Hyperdisk
// performance"). HDB_TOTAL_GB is regional. The IOPS and throughput
// metrics are per zone: the Limit has the zone name in Region.
const (
	hdbGBMetric   = "HDB_TOTAL_GB"
	hdbIOPSMetric = "HDB_TOTAL_IOPS"
	hdbMBpsMetric = "HDB_TOTAL_THROUGHPUT"
	hdbGBID       = "HDB-TOTAL-GB-per-project-region"
)

// diskMetric is the regional disk quota of a disk type.
func diskMetric(diskType string) string {
	switch diskType {
	case "pd-standard":
		return "DISKS_TOTAL_GB"
	case "hyperdisk-balanced":
		return hdbGBMetric
	}
	return "SSD_TOTAL_GB"
}

// RequestNeeds returns the regional quota need of one launch option: the
// family vCPUs (a spot option: PREEMPTIBLE_CPUS when the region has it),
// one instance, the boot disk and the sticky disk, the local SSDs, and
// one in-use address when the install gives each VM an external IP and
// the option is not private. A disk=fast Hyperdisk Balanced boot disk
// (provisioned IOPS) also needs its IOPS and throughput in the zone of
// the option (zonal needs). Global quotas and GPUs are not in the view.
func RequestNeeds(r provider.VMRequest, externalIP bool) []quotawire.Need {
	family := r.Family
	if family == "" {
		family = machine.FamilyOf(r.MachineType)
	}
	cpu := r.CPU
	if cpu <= 0 {
		cpu = machine.CPUs(r.MachineType)
	}
	disk := r.DiskType
	if disk == "" {
		disk = machine.DefaultDiskType(family)
	}
	c := provider.Candidate{MachineType: r.MachineType, Family: family, CPU: cpu, DiskType: disk, LocalSSDs: r.LocalSSDs}
	var out []quotawire.Need
	for _, u := range uses(c, labels.Spec{DiskGB: r.DiskGB}, r.Region, r.Spot, externalIP && !r.Private, cpu > 0) {
		if u.Key.Region == global || u.Amount <= 0 {
			continue
		}
		if u.Metric == preemptibleCPUs {
			out = append(out, quotawire.Need{Metric: preemptibleCPUs, Amount: u.Amount})
			continue
		}
		m := HeadroomMetric(u.Key)
		if m == "" {
			continue
		}
		n := quotawire.Need{Metric: m, Amount: u.Amount}
		if r.Spot && u.Unit == unitCPU {
			n.Unless = preemptibleCPUs
		}
		out = append(out, n)
	}
	if sd := r.Sticky; sd != nil && sd.SizeGB > 0 {
		// The sticky disk has the same quota as a boot disk of its type.
		m := diskMetric(cmp.Or(sd.DiskType, disk))
		i := slices.IndexFunc(out, func(n quotawire.Need) bool { return n.Metric == m })
		if i < 0 {
			out = append(out, quotawire.Need{Metric: m})
			i = len(out) - 1
		}
		out[i].Amount += float64(sd.SizeGB)
	}
	if disk == "hyperdisk-balanced" && machine.AboveBaseline(r.DiskIOPS, r.DiskMBps) {
		// disk=fast or disk_default_iops: the provisioned values count on
		// the zone quotas. The baseline does not count (AboveBaseline). A
		// disk with the default performance also counts on them; the
		// need leaves that out (not measured), the usage has it.
		out = append(out, quotawire.Need{Metric: hdbIOPSMetric, Amount: float64(r.DiskIOPS), Zonal: true})
		if r.DiskMBps > 0 {
			out = append(out, quotawire.Need{Metric: hdbMBpsMetric, Amount: float64(r.DiskMBps), Zonal: true})
		}
	}
	return out
}

// RegionalSource reads the regional limits and usage for the quota view.
// It implements quotawire.Source:
//
//   - one Compute regions.get per region: all regional metrics with the
//     usage of the project (PREEMPTIBLE_CPUS only when its limit is set);
//   - one Cloud Quotas call for CPUS-PER-VM-FAMILY (C4D, C4A, C4, N4 and
//     the other newer families): the limit per region and family. It
//     needs roles/cloudquotas.viewer; without it, these lines are left
//     out (the view does not stop such a launch);
//   - one aggregated instances list for the usage of those families (the
//     vCPUs of all VMs of the project that are not stopped or suspended;
//     see familyUsage);
//   - three Cloud Quotas calls for the Hyperdisk Balanced quotas:
//     HDB-TOTAL-GB per region, HDB-TOTAL-IOPS and HDB-TOTAL-THROUGHPUT
//     per zone. Then one aggregated disks list for their usage (see
//     hyperdiskUsage). The list runs only when a limit was read.
//
// The view calls Limits at most once per TTL, so each quota ID costs one
// call per TTL. When a Cloud Quotas call or a usage list fails, its lines
// are left out: the view does not skip an option for them (fail open).
// The source logs the first error of each call, and again after a good
// read.
type RegionalSource struct {
	API     API
	Project string
	Regions []string // the home region, the overflow regions and the other configured regions
	Log     *slog.Logger

	mu     sync.Mutex
	warned map[string]bool
}

// readFailed logs the error of the call what once until a good read
// (readOK).
func (s *RegionalSource) readFailed(what string, err error) {
	s.mu.Lock()
	first := !s.warned[what]
	if s.warned == nil {
		s.warned = map[string]bool{}
	}
	s.warned[what] = true
	s.mu.Unlock()
	if !first {
		return
	}
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	log.Warn("quota view: cannot read "+what+"; the view does not skip launch options for it", "err", err)
}

func (s *RegionalSource) readOK(what string) {
	s.mu.Lock()
	delete(s.warned, what)
	s.mu.Unlock()
}

// quotaInfo reads one quota info of the Cloud Quotas API.
func (s *RegionalSource) quotaInfo(ctx context.Context, id string) (*quotaInfo, bool) {
	var qi quotaInfo
	what := "the Cloud Quotas info " + id
	if err := s.API.Get(ctx, fmt.Sprintf("%sprojects/%s/locations/global/services/%s/quotaInfos/%s", quotasAPI, s.Project, computeService, id), &qi); err != nil {
		s.readFailed(what, err)
		return nil, false
	}
	s.readOK(what)
	return &qi, true
}

// vmFamilies are the families of the CPUS-PER-VM-FAMILY quota.
func vmFamilies() []string {
	var out []string
	for f, m := range familyCPU {
		if m == vmFamily {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return out
}

// Limits implements quotawire.Source.
func (s *RegionalSource) Limits(ctx context.Context) ([]quotaforecast.Limit, error) {
	var out []quotaforecast.Limit
	have := map[string]bool{}
	spot := map[string]bool{} // the regions with a PREEMPTIBLE_CPUS limit
	for _, region := range s.Regions {
		var resp struct {
			Quotas []computeQuota `json:"quotas"`
		}
		if err := s.API.Get(ctx, computeAPI+"projects/"+s.Project+"/regions/"+region, &resp); err != nil {
			return nil, fmt.Errorf("read compute quotas (%s): %w", region, err)
		}
		for _, q := range resp.Quotas {
			if q.Metric == preemptibleCPUs && q.Limit <= 0 {
				continue // not set: spot VMs use the family quotas
			}
			if q.Metric == preemptibleCPUs {
				spot[region] = true
			}
			out = append(out, quotaforecast.Limit{Region: region, Metric: q.Metric, Limit: q.Limit, Usage: q.Usage, HasUsage: true})
			have[region+"/"+q.Metric] = true
		}
	}
	out = append(out, s.familyLines(ctx, have, spot)...)
	out = append(out, s.hyperdiskLines(ctx, have)...)
	return out, nil
}

// familyLines returns the CPUS-PER-VM-FAMILY lines with their usage, or
// nil when the limit or the usage cannot be read.
func (s *RegionalSource) familyLines(ctx context.Context, have, spot map[string]bool) []quotaforecast.Limit {
	id := "CPUS-PER-VM-FAMILY-per-project-region"
	qi, ok := s.quotaInfo(ctx, id)
	if !ok {
		// No Cloud Quotas role: the Compute quotas only.
		return nil
	}
	var fam []quotaforecast.Limit
	for _, region := range s.Regions {
		for _, f := range vmFamilies() {
			m := strings.ToUpper(f) + "_CPUS"
			if have[region+"/"+m] {
				continue
			}
			if v, ok := qi.limitFor(QuotaKey{ID: id, Region: region, DimName: vmFamily, DimValue: strings.ToUpper(f)}); ok {
				fam = append(fam, quotaforecast.Limit{Region: region, Metric: m, Limit: v})
			}
		}
	}
	if len(fam) == 0 {
		return nil
	}
	used, silent, err := s.familyUsage(ctx, spot)
	if err != nil {
		// No usage: the family lines would count only our own inserts.
		// Leave them out (fail open) and keep the Compute quotas.
		s.readFailed("the instance list", err)
		return nil
	}
	s.readOK("the instance list")
	// A zone did not answer: the usage of its region is not known.
	fam = slices.DeleteFunc(fam, func(l quotaforecast.Limit) bool { return len(inRegion(silent, l.Region)) > 0 })
	for i := range fam {
		fam[i].Usage, fam[i].HasUsage = used[fam[i].Region+"/"+fam[i].Metric], true
	}
	return fam
}

// hyperdiskLines returns the Hyperdisk Balanced lines with their usage:
// HDB_TOTAL_GB for each region, HDB_TOTAL_IOPS and HDB_TOTAL_THROUGHPUT
// for each zone of the regions. A limit of -1 (no limit) gives no line.
// It returns nil when the usage cannot be read.
func (s *RegionalSource) hyperdiskLines(ctx context.Context, have map[string]bool) []quotaforecast.Limit {
	var lines []quotaforecast.Limit
	if qi, ok := s.quotaInfo(ctx, hdbGBID); ok {
		for _, region := range s.Regions {
			if have[region+"/"+hdbGBMetric] {
				continue // regions.get has it, with the usage
			}
			if v, ok := qi.limitFor(QuotaKey{ID: hdbGBID, Region: region}); ok && v >= 0 {
				lines = append(lines, quotaforecast.Limit{Region: region, Metric: hdbGBMetric, Limit: v})
			}
		}
	}
	for _, q := range []struct{ id, metric string }{{hdbIOPS, hdbIOPSMetric}, {hdbThroughput, hdbMBpsMetric}} {
		qi, ok := s.quotaInfo(ctx, q.id+"-per-project-zone")
		if !ok {
			continue
		}
		for _, region := range s.Regions {
			zones := qi.zoneLimits(region)
			names := make([]string, 0, len(zones))
			for z := range zones {
				names = append(names, z)
			}
			slices.Sort(names)
			for _, z := range names {
				if v := zones[z]; !math.IsInf(v, 1) {
					lines = append(lines, quotaforecast.Limit{Region: z, Metric: q.metric, Limit: v})
				}
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}
	used, err := s.hyperdiskUsage(ctx)
	if err != nil {
		// No usage: the lines would count only our own inserts.
		s.readFailed("the disk list", err)
		return nil
	}
	s.readOK("the disk list")
	for i := range lines {
		lines[i].Usage, lines[i].HasUsage = used[lines[i].Region+"/"+lines[i].Metric], true
	}
	return lines
}

// maxListPages is the most pages of one aggregated list (disks or
// instances) for the usage of the view. One page has at most 500 items,
// so the limit is 25,000 disks or VMs. A list with more pages gives
// pages.ErrIncomplete, not a partial sum. A partial sum is too low, and the
// view would then let a launch start that the quota stops. With the
// error, the caller gives no lines for the quota and logs a WARN once
// (readFailed): the documented path of an unreadable usage. A higher
// limit only moves the problem; the limit also stops a list whose page
// token does not end.
const maxListPages = 50

// hyperdiskUsage sums the Hyperdisk Balanced disks of the project: the
// size per region (REGION/HDB_TOTAL_GB), and the provisioned IOPS and
// throughput per zone (ZONE/HDB_TOTAL_IOPS, ZONE/HDB_TOTAL_THROUGHPUT).
// A disk at or below the baseline counts only its size, as in the need of
// a launch (AboveBaseline).
// The quotas count all such disks of the project, so the sum has all
// zonal Hyperdisk Balanced disks of the project, not only the disks of
// the install. It also has the disks with the default performance, the
// disks of stopped and suspended VMs and the disks that no VM uses. It
// reads one aggregated disks list (a field mask; 500 disks for each
// page). The instance list does not have the disk type and the
// provisioned values, so it cannot give this usage. Regional disks are
// not counted.
func (s *RegionalSource) hyperdiskUsage(ctx context.Context) (map[string]float64, error) {
	used := map[string]float64{}
	val := func(n json.Number) float64 {
		v, err := n.Float64()
		if err != nil {
			return 0
		}
		return v
	}
	err := pages.Each(maxListPages, func(token string) (string, error) {
		u := computeAPI + "projects/" + s.Project + "/aggregated/disks?maxResults=500&fields=" +
			url.QueryEscape("items/*/disks(type,sizeGb,provisionedIops,provisionedThroughput),nextPageToken")
		if token != "" {
			u += "&pageToken=" + url.QueryEscape(token)
		}
		var resp struct {
			Items map[string]struct {
				Disks []struct {
					Type       string      `json:"type"`
					SizeGB     json.Number `json:"sizeGb"`
					IOPS       json.Number `json:"provisionedIops"`
					Throughput json.Number `json:"provisionedThroughput"`
				} `json:"disks"`
			} `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := s.API.Get(ctx, u, &resp); err != nil {
			return "", err
		}
		for scope, it := range resp.Items {
			zone, ok := strings.CutPrefix(scope, "zones/")
			if !ok {
				continue
			}
			for _, d := range it.Disks {
				if path.Base(d.Type) != "hyperdisk-balanced" {
					continue
				}
				used[regionOf(zone)+"/"+hdbGBMetric] += val(d.SizeGB)
				if machine.AboveBaseline(int(val(d.IOPS)), int(val(d.Throughput))) {
					used[zone+"/"+hdbIOPSMetric] += val(d.IOPS)
					used[zone+"/"+hdbMBpsMetric] += val(d.Throughput)
				}
			}
		}
		return resp.NextPageToken, nil
	})
	if err != nil {
		return nil, err
	}
	return used, nil
}

// familyUsage sums the vCPUs of the VMs of the project per region and
// family quota metric (C4D_CPUS). The rules (docs/quotas.md, "VM states
// and quota usage"):
//
//   - The Compute Engine quota page: "CPU quotas apply to running VMs".
//     A stopped VM (TERMINATED, STOPPED) does not count.
//   - The documentation does not say if a SUSPENDED VM holds CPU quota.
//     The view does not count it: an undercount costs one insert with a
//     quota error, an overcount stops launches that can start.
//   - The documentation does not say if a VM in STOPPING or SUSPENDING
//     holds CPU quota. The view counts it, for the short time of the
//     operation.
//   - In a region with a preemptible quota (spot, a PREEMPTIBLE_CPUS
//     limit above 0), spot and preemptible VMs "can only consume
//     preemptible quota". The view does not count them in the family
//     quota of that region. spot has these regions.
//
// silent has the zones that did not answer (package partial): the sum of their
// regions is too low.
func (s *RegionalSource) familyUsage(ctx context.Context, spot map[string]bool) (used map[string]float64, silent []string, err error) {
	type warning struct {
		Code string `json:"code"`
	}
	used = map[string]float64{}
	err = pages.Each(maxListPages, func(token string) (string, error) {
		u := computeAPI + "projects/" + s.Project + "/aggregated/instances?maxResults=500&returnPartialSuccess=true&fields=" +
			url.QueryEscape("unreachables,warning/code,items/*/warning/code,items/*/instances(machineType,status,scheduling(provisioningModel,preemptible)),nextPageToken")
		if token != "" {
			u += "&pageToken=" + url.QueryEscape(token)
		}
		var resp struct {
			Items map[string]struct {
				Warning   warning `json:"warning"`
				Instances []struct {
					MachineType string `json:"machineType"`
					Status      string `json:"status"`
					Scheduling  struct {
						ProvisioningModel string `json:"provisioningModel"`
						Preemptible       bool   `json:"preemptible"`
					} `json:"scheduling"`
				} `json:"instances"`
			} `json:"items"`
			NextPageToken string   `json:"nextPageToken"`
			Unreachables  []string `json:"unreachables"`
			Warning       warning  `json:"warning"`
		}
		if err := s.API.Get(ctx, u, &resp); err != nil {
			return "", err
		}
		p := partial.Page{Unreachables: resp.Unreachables, Warning: resp.Warning.Code, Zones: map[string]string{}}
		for scope, it := range resp.Items {
			zone, ok := strings.CutPrefix(scope, "zones/")
			if !ok {
				continue
			}
			p.Zones[scope] = it.Warning.Code
			for _, in := range it.Instances {
				switch in.Status {
				case "TERMINATED", "STOPPED", "SUSPENDED":
					continue
				}
				region := regionOf(zone)
				if spot[region] && (in.Scheduling.ProvisioningModel == "SPOT" || in.Scheduling.Preemptible) {
					continue // on PREEMPTIBLE_CPUS (regions.get has its usage)
				}
				mt := path.Base(in.MachineType)
				f := machine.FamilyOf(mt)
				if familyCPU[f] != vmFamily {
					continue
				}
				used[region+"/"+strings.ToUpper(f)+"_CPUS"] += float64(machine.CPUs(mt))
			}
		}
		silent = partial.Merge(silent, p.Silent(func(string) bool { return true }))
		return resp.NextPageToken, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return used, silent, nil
}

// KeyForMetric returns the quota key of a regional metric of the view:
// C4D_CPUS is CPUS-PER-VM-FAMILY with vm_family=C4D, HDB_TOTAL_GB is
// HDB-TOTAL-GB, HDB_TOTAL_IOPS in a zone is HDB-TOTAL-IOPS-per-project-zone
// with zone=ZONE, and other metrics have their own quota ID.
func KeyForMetric(region, metric string) QuotaKey {
	if f, ok := strings.CutSuffix(metric, "_CPUS"); ok && familyCPU[strings.ToLower(f)] == vmFamily {
		return QuotaKey{ID: "CPUS-PER-VM-FAMILY-per-project-region", Region: region, DimName: vmFamily, DimValue: f}
	}
	if metric == hdbGBMetric {
		return QuotaKey{ID: hdbGBID, Region: region}
	}
	if metric == hdbIOPSMetric || metric == hdbMBpsMetric {
		// A zonal metric: the skip has the zone in place of the region.
		id := hdbIOPS
		if metric == hdbMBpsMetric {
			id = hdbThroughput
		}
		if strings.Count(region, "-") == 2 {
			return QuotaKey{ID: id + "-per-project-zone", DimName: "zone", DimValue: region}
		}
		return QuotaKey{ID: id + "-per-project-region", Region: region}
	}
	return QuotaKey{ID: metricQuotaID(metric, region), Region: region}
}

// BurstRequest is the quota request of a burst hint: the limit for the
// largest burst of the last hour (Hint.Ask). Command prints the gcloud
// command; "jobvm quota request" sends it after a confirmation.
func BurstRequest(h quotawire.Hint) QuotaRequest {
	k := KeyForMetric(h.Region, h.Metric)
	return QuotaRequest{Key: k, Unit: h.Unit(), PrefID: newPrefID(k), Current: h.Limit, Value: h.Ask,
		Justification: fmt.Sprintf("JobVM self-hosted CI runners (one VM per job) in %s: bursts of %s %s; the limit %s holds %d VMs.",
			h.Region, num(h.Ask), h.Unit(), num(h.Limit), h.Fits)}
}

// burstHints returns the burst hints of the stored quota view of the
// controller, one for each quota that skipped launch options in the last 24 h,
// and the view.
func (c *Checker) burstHints(ctx context.Context, st apiState, r *provider.Result) ([]quotawire.Hint, quotawire.Snapshot) {
	raw, _, err := st.Get(ctx, quotawire.StateKey(c.F.Get("JOBVM_ENV", "production")))
	if err != nil {
		r.Details = append(r.Details, r.ReadErrors.Line("cannot read the quota view of the launcher: "+err.Error()))
	}
	if err != nil || len(raw) == 0 {
		return nil, quotawire.Snapshot{}
	}
	var s quotawire.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		r.Details = append(r.Details, r.ReadErrors.Line("bad quota view state of the launcher: "+core.Trunc(err.Error(), 100)))
		return nil, quotawire.Snapshot{}
	}
	return quotawire.Hints(s, c.now()), s
}

// askAs gives the hints the values of the requests, so a hint and its request
// name one value.
func askAs(hs []quotawire.Hint, reqs []QuotaRequest) {
	for i, h := range hs {
		for _, q := range reqs {
			if q.Key == KeyForMetric(h.Region, h.Metric) {
				hs[i].Ask = q.Value
			}
		}
	}
}

// burstTexts adds the hints to the result of gcp.quota-headroom: a WARN with
// one line for each.
func burstTexts(r *provider.Result, hs []quotawire.Hint, reqs []QuotaRequest) {
	if len(hs) == 0 {
		return
	}
	askAs(hs, reqs)
	var texts []string
	for _, h := range hs {
		texts = append(texts, h.Text())
		r.Details = append(r.Details, "burst: "+h.Text())
	}
	if r.Status != provider.Fail {
		r.Status = provider.Warn
	}
	msg := strings.Join(texts, "; ")
	if r.Reason == "" {
		r.Reason = msg
	} else {
		r.Reason = msg + "; " + r.Reason
	}
}
