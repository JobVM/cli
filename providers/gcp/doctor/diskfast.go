// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// gcp.disk-fast-quota: the Hyperdisk Balanced performance quotas for the
// disk=fast boot disk (Terraform disk_fast_iops and disk_fast_mbps;
// machine/fastdisk.go). See docs/quotas.md, "Hyperdisk performance".
//
// The Compute Engine quota page (docs.cloud.google.com/compute/resource-usage,
// last updated 2026-11-10) names two quotas:
//
//   - HDB-TOTAL-IOPS: "the total amount of IOPS that you can provision for
//     all Hyperdisk Balanced disks in a zone";
//   - HDB-TOTAL-THROUGHPUT: "the total amount of throughput that you can
//     provision for all Hyperdisk Balanced disks in a zone".
//
// The Cloud Quotas API has each one per region and per zone
// (HDB-TOTAL-IOPS-per-project-region, HDB-TOTAL-IOPS-per-project-zone).
// The Compute regions.get call does not list them. The check reads the
// four quota infos (read-only) and compares the worst case: all max_vms
// concurrent jobs use disk=fast on a Hyperdisk shape, in one zone. The
// Cloud Quotas API gives no usage, so other disks of the project are not
// counted.
//
// The worst case is real only when the install uses disk=fast for jobs
// without the label disk= (diskFastDefaults): disk_default = fast,
// optimize_default = speed (the auto mode can choose disk=fast), or a
// preset or fleet of the catalog with disk=fast. Else only jobs with the
// label disk=fast use it, and the check cannot count them: a limit below
// the worst case gives PASS with an info line, not WARN or FAIL.
//
// The unit of the throughput: the Hyperdisk Balanced page
// (docs.cloud.google.com/compute/docs/disks/hd-types/hyperdisk-balanced,
// read 2026-11-29) gives the provisioned throughput in MiB/s ("up to
// 160,000 IOPS and 2,400 MiB/s of throughput"). The Compute API field
// provisionedThroughput (disks reference) is the same number. The quota
// page (docs.cloud.google.com/compute/resource-usage, read 2026-11-29)
// names HDB-TOTAL-THROUGHPUT "Hyperdisk Balanced Throughput (MB/s)" and
// counts "the total amount of throughput that you can provision": the
// sum of the provisionedThroughput values. So the need of one VM is
// disk_fast_mbps with no conversion, and the check writes MiB/s, the
// unit of the knob (unitMBps). The same page tells that the baseline
// (3,000 IOPS and 140 MiB/s of each disk) does not count against the
// quota; the check counts the full value, so it is an upper bound.

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/catalog"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/machine"
)

// The Cloud Quotas IDs of the Hyperdisk Balanced performance quotas,
// without the "-per-project-region" or "-per-project-zone" suffix.
const (
	hdbIOPS       = "HDB-TOTAL-IOPS"
	hdbThroughput = "HDB-TOTAL-THROUGHPUT"
)

// fastPerf returns the disk=fast IOPS and throughput of the install
// (JOBVM_DISK_FAST_IOPS, JOBVM_DISK_FAST_MBPS; 0 or a bad value: the
// default). The controller refuses a bad value (gcp.NewSizer).
func fastPerf(f *Facts) (iops, mbps int) {
	n := func(k string, def int) int {
		v, err := strconv.Atoi(f.Get(k, ""))
		if err != nil || v <= 0 {
			return def
		}
		return v
	}
	return n("JOBVM_DISK_FAST_IOPS", machine.DefaultFastIOPS), n("JOBVM_DISK_FAST_MBPS", machine.DefaultFastMBps)
}

// zoneLimit returns the smallest limit of the zones of the region, and
// that zone. A zone entry (dimension zone=Z) wins over a default entry
// (applicable locations). A value of -1 is no limit (+Inf). ok is false
// when no entry applies to a zone of the region.
func (qi *quotaInfo) zoneLimit(region string) (limit float64, zone string, ok bool) {
	limit = math.Inf(1)
	for z, v := range qi.zoneLimits(region) {
		if v < limit || (v == limit && (zone == "" || z < zone)) {
			limit, zone, ok = v, z, true
		}
	}
	return limit, zone, ok
}

// zoneLimits returns the limit of each zone of the region. A zone entry
// (dimension zone=Z) wins over a default entry (applicable locations). A
// value of -1 is no limit (+Inf). A bad value leaves the zone out.
func (qi *quotaInfo) zoneLimits(region string) map[string]float64 {
	per := map[string]float64{}
	value := func(d int) float64 {
		v := qi.DimensionsInfos[d].Details.Value
		if v == nil {
			return 0 // no value: no quota
		}
		f, err := v.Float64()
		if err != nil {
			return math.NaN()
		}
		if f < 0 {
			return math.Inf(1)
		}
		return f
	}
	for i, d := range qi.DimensionsInfos {
		if z, has := d.Dimensions["zone"]; has && len(d.Dimensions) == 1 && regionOf(z) == region {
			per[z] = value(i)
		}
	}
	for i, d := range qi.DimensionsInfos {
		if len(d.Dimensions) != 0 {
			continue
		}
		for _, z := range d.ApplicableLocations {
			if _, set := per[z]; !set && regionOf(z) == region && strings.Count(z, "-") == 2 {
				per[z] = value(i)
			}
		}
	}
	for z, v := range per {
		if math.IsNaN(v) {
			delete(per, z)
		}
	}
	return per
}

// diskFastLine is one quota of the check.
type diskFastLine struct {
	Key    QuotaKey // Region set: the regional quota; DimName zone: the zonal one
	Unit   string
	PerVM  float64
	Peak   float64
	Limit  float64 // +Inf: no limit
	Status provider.Status
	Note   string
}

func (l diskFastLine) text() string {
	k := l.Key.String()
	if strings.HasSuffix(l.Key.ID, "-zone") && l.Key.DimValue == "" {
		k += " (zones)" // not read: no zone known
	}
	s := fmt.Sprintf("%s %s: need %s %s (1 VM: %s)", string(l.Status), k, num(l.Peak), l.Unit, num(l.PerVM))
	switch {
	case l.Status == provider.Skip:
		s += ", limit unknown"
	case math.IsInf(l.Limit, 1):
		s += ", no limit"
	default:
		s += ", limit " + num(l.Limit)
	}
	if l.Note != "" {
		s += ": " + l.Note
	}
	return s
}

// evalDiskFast sets the status of a line: FAIL when one VM does not fit,
// WARN when the peak does not fit, else PASS.
func evalDiskFast(l *diskFastLine, peakJobs int) {
	switch {
	case math.IsInf(l.Limit, 1):
		l.Status = provider.Pass
	case l.Limit < l.PerVM:
		l.Status, l.Note = provider.Fail, "no disk=fast VM fits"
	case l.Limit < l.Peak:
		l.Status, l.Note = provider.Warn, fmt.Sprintf("fits %d of %d jobs", int(math.Floor(l.Limit/l.PerVM)), peakJobs)
	default:
		l.Status = provider.Pass
	}
}

// diskFastDefaults returns the settings of the install that give
// disk=fast to jobs without the label disk=. Empty: only jobs with the
// label disk=fast use it. A bad value is left out; the controller
// refuses it.
func diskFastDefaults(f *Facts) []string {
	var out []string
	if c, err := labels.ParseDiskClass(f.Get("JOBVM_DISK_DEFAULT", "")); err == nil && c == labels.DiskFast {
		out = append(out, "disk_default = fast")
	}
	if g, err := labels.ParseOptimize(f.Get("JOBVM_OPTIMIZE_DEFAULT", "")); err == nil && g == labels.OptimizeSpeed {
		out = append(out, "optimize_default = speed (the auto mode can choose disk=fast)")
	}
	cat, err := catalog.Parse([]byte(f.Get("JOBVM_CATALOG", "")))
	if err != nil {
		return out
	}
	// fast applies the label parts in order (a fleet: the preset, then
	// the parts of the fleet) and tells if the disk class is fast.
	fast := func(parts ...string) bool {
		s := labels.Defaults()
		for _, part := range strings.Split(strings.Join(parts, "/"), "/") {
			if k, v, ok := strings.Cut(part, "="); ok {
				_ = s.Set(strings.TrimSpace(k), strings.TrimSpace(v)) // a bad part: catalog.Parse refused it
			}
		}
		return s.DiskClass == labels.DiskFast
	}
	var names []string
	for name, p := range cat.Presets {
		if fast(p.Labels) {
			names = append(names, "preset "+name)
		}
	}
	for name, fl := range cat.Fleets {
		var base string
		if p := cat.Presets[fl.Runner]; p != nil {
			base = p.Labels
		}
		if fast(base, fl.Labels) {
			names = append(names, "fleet "+name)
		}
	}
	slices.Sort(names)
	for _, n := range names {
		out = append(out, n+" with disk=fast")
	}
	return out
}

func (c *Checker) diskFastQuota(ctx context.Context) provider.Result {
	return DiskFastQuota(ctx, c.API, c.F)
}

// DiskFastQuota is the check gcp.disk-fast-quota.
func DiskFastQuota(ctx context.Context, api API, f *Facts) provider.Result {
	iops, mbps := fastPerf(f)
	peak := f.IntParam("max-vms", 10)
	region := cmp.Or(f.Region, "us-central1")
	var lines []diskFastLine
	var readErr error
	for _, q := range []struct {
		id, unit string
		perVM    int
	}{{hdbIOPS, unitIOPS, iops}, {hdbThroughput, unitMBps, mbps}} {
		for _, scope := range []string{"region", "zone"} {
			id := q.id + "-per-project-" + scope
			l := diskFastLine{Key: QuotaKey{ID: id, Region: region}, Unit: q.unit, PerVM: float64(q.perVM), Peak: float64(q.perVM * peak)}
			var qi quotaInfo
			err := api.Get(ctx, fmt.Sprintf("%sprojects/%s/locations/global/services/%s/quotaInfos/%s", quotasAPI, f.Project, computeService, id), &qi)
			var ok bool
			switch {
			case err != nil:
				readErr = cmp.Or(readErr, err)
			case scope == "region":
				l.Limit, ok = qi.limitFor(l.Key)
				if ok && l.Limit < 0 {
					l.Limit = math.Inf(1)
				}
			default:
				var zone string
				l.Limit, zone, ok = qi.zoneLimit(region)
				if ok {
					l.Key = QuotaKey{ID: id, DimName: "zone", DimValue: zone}
				}
			}
			if !ok {
				l.Status = provider.Skip
			} else {
				evalDiskFast(&l, peak)
			}
			lines = append(lines, l)
		}
	}
	r := provider.Result{Status: provider.Pass}
	read := 0
	var short, fails []string
	for _, l := range lines {
		r.Details = append(r.Details, l.text())
		switch l.Status {
		case provider.Skip:
			continue
		case provider.Fail:
			fails = append(fails, l.Key.String())
		case provider.Warn:
			short = append(short, l.Key.String())
		}
		read++
		r.Status = core.Worse(r.Status, l.Status)
	}
	r.Details = append(r.Details, fmt.Sprintf("disk=fast on a Hyperdisk shape: %d IOPS, %d %s per VM (disk_fast_iops, disk_fast_mbps); worst case: %d jobs in one zone; the usage of other disks is not read", iops, mbps, unitMBps, peak))
	defaults := diskFastDefaults(f)
	if len(defaults) > 0 {
		r.Details = append(r.Details, "disk=fast for jobs without disk=: "+strings.Join(defaults, ", "))
	}
	if readErr != nil {
		r.Details = append(r.Details, r.ReadErrors.Line("Cloud Quotas API: "+core.Trunc(readErr.Error(), 120)))
	}
	labelOnly := len(defaults) == 0 && (r.Status == provider.Fail || r.Status == provider.Warn)
	switch {
	case read == 0:
		r.Status = provider.Skip
		r.Reason = "the Hyperdisk Balanced IOPS and throughput limits were not read (Cloud Quotas API)"
		r.Fix = "enable cloudquotas.googleapis.com and grant roles/cloudquotas.viewer to the caller"
	case r.Status == provider.Fail:
		r.Reason = "no disk=fast VM on a Hyperdisk shape fits: " + strings.Join(fails, ", ")
	case r.Status == provider.Warn:
		r.Reason = fmt.Sprintf("below the peak of %d disk=fast jobs: %s", peak, strings.Join(short, ", "))
	default:
		r.Reason = fmt.Sprintf("the Hyperdisk Balanced IOPS and throughput limits hold %d disk=fast jobs", peak)
	}
	if labelOnly {
		// No default gives disk=fast: only jobs with the label disk=fast
		// use it. The worst case is noise (docs/quotas.md).
		what := "the worst case does not fit"
		if r.Status == provider.Fail {
			what = "no disk=fast VM on a Hyperdisk shape fits"
		}
		r.Details = append(r.Details, fmt.Sprintf("info: %s (%s), but only jobs with the label disk=fast use it: disk_default is not fast, optimize_default is not speed, and no preset or fleet has disk=fast", what, r.Reason))
		r.Status = provider.Pass
		r.Reason = "disk=fast is not a default of the install; the Hyperdisk Balanced limits are below the worst case (see the info line)"
	}
	if r.Status == provider.Fail || r.Status == provider.Warn || labelOnly {
		for _, l := range lines {
			if l.Status != provider.Fail && l.Status != provider.Warn {
				continue
			}
			q := QuotaRequest{Key: l.Key, Unit: l.Unit, PrefID: newPrefID(l.Key), Current: l.Limit, Value: l.Peak,
				Justification: fmt.Sprintf("JobVM self-hosted CI runners (one VM per job): %d VMs with a Hyperdisk Balanced boot disk of %s %s each.", peak, num(l.PerVM), l.Unit)}
			present := NewPresentLimits(nil, nil, quotaforecast.Snapshot{}, quotawire.Snapshot{}, time.Time{})
			present.AddLive(l.Key, l.Limit)
			if d := present.Decide(q); d.Print {
				r.Details = append(r.Details, askLine(d.Request, f.Project))
			} else {
				r.Details = append(r.Details, d.Note)
			}
		}
		if !labelOnly {
			r.Fix = "ask for more quota (the gcloud command of each \"ask for\" line), lower disk_fast_iops / disk_fast_mbps, or give the doctor your real number of disk=fast jobs at one time (--max-vms N)"
		}
	}
	return r
}
