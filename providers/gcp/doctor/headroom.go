// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The GCP part of the quota headroom forecast (internal/quotaforecast,
// docs/quotas.md "Quota headroom forecast"): the quota use of a runner VM,
// the limits of the quotas of the install plan, and the doctor check
// gcp.quota-headroom. All API calls are read-only.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/docsurl"
	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/labels"
	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
	"github.com/jobvm/cli/providers/gcp/machine"
)

// HeadroomMetric is the metric label of a quota in jobvm_quota_headroom:
// the Compute metric name (CPUS, N2D_CPUS, INSTANCES, IN_USE_ADDRESSES,
// SSD_TOTAL_GB), FAMILY_CPUS for a CPUS-PER-VM-FAMILY quota (C4A_CPUS),
// or HDB_TOTAL_GB. "" for a quota that the forecast leaves out.
func HeadroomMetric(k QuotaKey) string {
	if k.Region == global {
		return ""
	}
	switch {
	case strings.HasPrefix(k.ID, "PREEMPTIBLE-"), strings.HasPrefix(k.ID, "LOCAL-SSD-"), strings.Contains(k.ID, "GPUS"):
		return ""
	case k.ID == "CPUS-PER-VM-FAMILY-per-project-region" && k.DimName == vmFamily:
		return k.DimValue + "_CPUS"
	case k.ID == "HDB-TOTAL-GB-per-project-region":
		return "HDB_TOTAL_GB"
	case k.DimName != "":
		return ""
	}
	return QuotaMetricFor(k.ID)
}

func regionOf(zone string) string {
	if i := strings.LastIndexByte(zone, '-'); i > 0 {
		return zone[:i]
	}
	return zone
}

// VMUses returns the quota use of one runner VM: vCPUs of its family
// quota, one instance, the boot disk GB, and one in-use address when the
// install gives each VM an external IP. The data comes from the VM
// metadata of the launcher (jobvm-family, jobvm-vcpu, jobvm-disk-gb,
// jobvm-region) or, without it, from the machine type and the zone.
func VMUses(in provider.Instance, externalIP bool) []quotaforecast.Usage {
	md := in.Metadata
	family := md["jobvm-family"]
	if family == "" {
		family = machine.FamilyOf(in.MachineType)
	}
	cpu, _ := strconv.Atoi(md["jobvm-vcpu"])
	if cpu <= 0 {
		cpu = machine.CPUs(in.MachineType)
	}
	disk, _ := strconv.Atoi(md["jobvm-disk-gb"])
	region := md["jobvm-region"]
	if region == "" {
		region = regionOf(in.Zone)
	}
	c := provider.Candidate{MachineType: in.MachineType, Family: family, CPU: cpu, DiskType: machine.DefaultDiskType(family)}
	s := labels.Spec{DiskGB: disk}
	var out []quotaforecast.Usage
	for _, u := range uses(c, s, region, false, externalIP, cpu > 0) {
		if m := HeadroomMetric(u.Key); m != "" && u.Amount > 0 {
			out = append(out, quotaforecast.Usage{Region: region, Metric: m, Amount: u.Amount})
		}
	}
	return out
}

// HeadroomSource reads the limits of the quotas that the install plan
// uses (gcp.quota), in the home region and the overflow regions. It
// implements quotaforecast.Source.
type HeadroomSource struct {
	API API
	F   *Facts
}

// Keys returns the quotas of the plan that the forecast covers.
func (h *HeadroomSource) Keys() ([]QuotaKey, error) {
	seen := map[QuotaKey]bool{}
	var keys []QuotaKey
	add := func(k QuotaKey) {
		if !seen[k] && HeadroomMetric(k) != "" {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for _, region := range append([]string{h.F.Region}, h.F.OverflowRegions()...) {
		need, err := Needs(QuotaConfigOf(h.F.ForRegion(region)))
		if err != nil {
			return nil, err
		}
		for _, d := range need.Demands {
			add(d.Key)
			for _, a := range d.Alts {
				add(a.Key)
			}
		}
	}
	return keys, nil
}

// Limits implements quotaforecast.Source: one regions.get per region,
// and one Cloud Quotas call per quota ID that Compute does not list.
func (h *HeadroomSource) Limits(ctx context.Context) ([]quotaforecast.Limit, error) {
	keys, err := h.Keys()
	if err != nil {
		return nil, err
	}
	compute := map[string]map[string]computeQuota{}
	infos := map[string]*quotaInfo{}
	var infoErr error
	var out []quotaforecast.Limit
	for _, k := range keys {
		if compute[k.Region] == nil {
			var resp struct {
				Quotas []computeQuota `json:"quotas"`
			}
			if err := h.API.Get(ctx, computeAPI+"projects/"+h.F.Project+"/regions/"+k.Region, &resp); err != nil {
				return nil, fmt.Errorf("read compute quotas (%s): %w", k.Region, err)
			}
			m := map[string]computeQuota{}
			for _, q := range resp.Quotas {
				m[q.Metric] = q
			}
			compute[k.Region] = m
		}
		l := quotaforecast.Limit{Region: k.Region, Metric: HeadroomMetric(k)}
		if q, ok := compute[k.Region][QuotaMetricFor(k.ID)]; ok && k.DimName == "" {
			l.Limit, l.Usage, l.HasUsage = q.Limit, q.Usage, true
			out = append(out, l)
			continue
		}
		qi, ok := infos[k.ID]
		if !ok {
			var v quotaInfo
			err := h.API.Get(ctx, fmt.Sprintf("%sprojects/%s/locations/global/services/%s/quotaInfos/%s", quotasAPI, h.F.Project, computeService, k.ID), &v)
			if err != nil {
				if infoErr == nil {
					infoErr = err
				}
			} else {
				qi = &v
			}
			infos[k.ID] = qi
		}
		if qi == nil {
			continue
		}
		if v, ok := qi.limitFor(k); ok {
			l.Limit = v
			out = append(out, l)
		}
	}
	if len(out) == 0 && infoErr != nil {
		//lint:ignore ST1005 the text starts with the name of a Google API.
		return nil, fmt.Errorf("Cloud Quotas API: %w", infoErr)
	}
	return out, nil
}

// quotaHeadroom is the doctor check gcp.quota-headroom: it reads the
// forecast of the controller from the state bucket (the janitor writes
// it). WARN when the peak of the last days would use more than the
// threshold of a quota. It never fails.
func (c *Checker) quotaHeadroom(ctx context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	bucket := c.F.Get("JOBVM_STATE_BUCKET", "")
	if bucket == "" {
		return warn("apply the Terraform module: it sets JOBVM_STATE_BUCKET",
			"no JOBVM_STATE_BUCKET: the doctor cannot read the quota forecast of the controller")
	}
	st := apiState{API: c.API, Bucket: bucket, Prefix: "state/"}
	r, low, fc := c.headroomOf(ctx, st)
	hs, view := c.burstHints(ctx, st, &r) // the quota view of the launcher (quotaview.go)
	reqs, err := c.raiseToPeak(ctx, headroomRequests(low, hs))
	burstTexts(&r, hs, reqs)
	if err != nil {
		r.Details = append(r.Details, r.ReadErrors.Line("cannot read the need of the planned peak: "+core.Trunc(err.Error(), 100)))
	}
	var w quotaWaits
	if len(hs) > 0 {
		var err error
		if w, err = c.readQuotaWaits(ctx); err != nil {
			r.Details = append(r.Details, r.ReadErrors.Line("cannot read the jobs that waited for quota: "+core.Trunc(err.Error(), 100)))
		} else {
			r.Details = append(r.Details, "waited for quota in 24 h: "+w.text(w.Jobs))
		}
	}
	ds := c.askLines(ctx, &r, reqs, fc, view, len(low) > 0)
	c.headroomShort(&r, fc, hs, reqs, ds, w)
	return r
}

// headroomRequests returns one quota request for each quota of the hints
// and of the forecast lines above the threshold. A quota in both lists
// gets the larger value.
func headroomRequests(low []QuotaRequest, hs []quotawire.Hint) []QuotaRequest {
	var out []QuotaRequest
	at := map[QuotaKey]int{}
	for _, h := range hs {
		q := BurstRequest(h)
		at[q.Key] = len(out)
		out = append(out, q)
	}
	for _, q := range low {
		i, ok := at[q.Key]
		switch {
		case !ok:
			out = append(out, q)
		case q.Value > out[i].Value:
			out[i] = q
		}
	}
	return out
}

// lowRequest is the request that brings the forecast of a line to the
// threshold of the warning.
func lowRequest(l quotaforecast.Line, threshold float64) QuotaRequest {
	k := KeyForMetric(l.Region, l.Metric)
	unit := quotawire.Hint{Metric: l.Metric}.Unit()
	v := math.Ceil(l.Forecast/threshold - 1e-9)
	return QuotaRequest{Key: k, Unit: unit, PrefID: newPrefID(k), Current: l.Limit, Value: v,
		Justification: fmt.Sprintf("JobVM self-hosted CI runners (one VM per job) in %s: the peak use of 7 days is %s of the limit %s.",
			l.Region, strings.TrimSpace(num(l.Forecast)+" "+unit), num(l.Limit))}
}

// askLines adds the detail line of each request (PresentLimits.Decide) and
// the fix: the gcloud command, or why there is none. replace: the fix of r
// is about the same quotas, so the new fix replaces it. It returns the
// decision for each request.
func (c *Checker) askLines(ctx context.Context, r *provider.Result, reqs []QuotaRequest, fc quotaforecast.Snapshot, view quotawire.Snapshot, replace bool) map[QuotaKey]Decision {
	if len(reqs) == 0 {
		return nil
	}
	ds := map[QuotaKey]Decision{}
	prefs, err := ListQuotaPrefs(ctx, c.API, c.F.Project)
	if err != nil {
		r.Details = append(r.Details, r.ReadErrors.Line(prefErrLine(err)))
	}
	present := NewPresentLimits(prefs, err, fc, view, c.now())
	asks := 0
	var pending, unknown []string
	for _, q := range reqs {
		d := present.Decide(q)
		ds[q.Key] = d
		switch {
		case d.Print:
			asks++
			r.Details = append(r.Details, askLine(d.Request, c.F.Project))
		case d.Unknown:
			unknown = append(unknown, q.Key.String())
		default:
			if d.Pending != "" {
				pending = append(pending, d.Pending)
			}
			r.Details = append(r.Details, d.Note)
		}
	}
	if len(unknown) > 0 {
		r.Details = append(r.Details, r.ReadErrors.Line(unknownLimit+": "+strings.Join(unknown, ", ")))
	}
	r.Details = append(r.Details, "console: "+QuotaConsoleURL(c.F.Project))
	const lower = ", or lower the peak (max_vms, fleet max_vms)"
	var do []string
	if asks > 0 {
		do = append(do, `run the gcloud command of each "ask for" line for the quotas that you need (jobvm quota request covers only the quotas of the planned peak)`+lower)
	}
	if len(pending) > 0 {
		w := waitFix(pending)
		if asks == 0 {
			w += lower
		}
		do = append(do, w)
	}
	if len(unknown) > 0 {
		do = append(do, "look at the quotas with a limit that is not known in the Cloud console ("+QuotaConsoleURL(c.F.Project)+")")
	}
	if len(do) == 0 {
		do = append(do, "no action: each limit is already large enough, and the WARN ends 24 h after the last skipped launch")
	}
	fix := strings.Join(do, "; ") + docsurl.Links("; docs/quotas.md")
	if r.Fix != "" && !replace {
		fix += "; " + r.Fix
	}
	r.Fix = fix
	return ds
}

// askLine is the detail line of a quota request.
func askLine(q QuotaRequest, project string) string {
	return fmt.Sprintf("ask for %s = %s: %s", q.Key, num(q.Value), q.Command(project, ""))
}

// prefErrLine is the detail line for a failed read of the quota requests.
func prefErrLine(err error) string {
	return "cannot read the quota requests: " + core.Trunc(err.Error(), 80) + ". One can exist already: jobvm quota status"
}

// waitFix is the fix for requests that Google did not answer yet.
func waitFix(ids []string) string {
	return "wait for the answer of Google to the request " + strings.Join(ids, ", ") + " (jobvm quota status)"
}

// headroomOf is the forecast part of gcp.quota-headroom. It also returns
// the requests for the quotas above the threshold, and the stored forecast.
func (c *Checker) headroomOf(ctx context.Context, st apiState) (provider.Result, []QuotaRequest, quotaforecast.Snapshot) {
	raw, _, err := st.Get(ctx, quotaforecast.StateKey(c.F.Get("JOBVM_ENV", "production")))
	if err != nil {
		r := c.stateErr("quota forecast state", err)
		if r.Status == provider.Fail {
			r.Status = provider.Warn
		}
		return r, nil, quotaforecast.Snapshot{}
	}
	if len(raw) == 0 {
		return skip("no quota forecast yet: the janitor writes it (controller version with the quota headroom forecast)"), nil, quotaforecast.Snapshot{}
	}
	var s quotaforecast.Snapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		return warn("delete the quota forecast object in the state bucket; the janitor writes it again (gcp.janitor)", "bad quota forecast state: %v", err), nil, quotaforecast.Snapshot{}
	}
	s = s.Current(c.now())
	return HeadroomResult(s, c.now()), lowRequests(s), s
}

// HeadroomResult turns a stored forecast into the doctor result.
func HeadroomResult(s quotaforecast.Snapshot, now time.Time) provider.Result {
	var warns []string
	low := 2.0
	for _, l := range s.Lines {
		if l.Warn {
			warns = append(warns, fmt.Sprintf("%s %s (%.0f%%)", l.Region, l.Metric, 100*l.Ratio()))
		}
		low = math.Min(low, l.Headroom)
	}
	var r provider.Result
	switch {
	case len(s.Lines) == 0:
		r = skip("the quota forecast has no limits yet (read error: %s)", cmp.Or(s.Error, "none"))
	case len(warns) > 0:
		r = warn(docsurl.Links("ask for more quota or lower the peak (max_vms, fleet max_vms); docs/quotas.md"),
			"the peak of the last %s would use more than %.0f%% of: %s", windowText(s.Window), 100*s.Threshold, strings.Join(warns, ", "))
	default:
		r = pass("the peak of the last %s fits all %d quotas; lowest headroom %.0f%%", windowText(s.Window), len(s.Lines), 100*low)
	}
	if !s.Read.IsZero() {
		r.Details = append(r.Details, fmt.Sprintf("limits read %s ago", core.Short(now.Sub(s.Read))))
	}
	if s.Error != "" {
		r.Details = append(r.Details, r.ReadErrors.Line("last limit read failed: "+core.Trunc(s.Error, 160)))
	}
	for _, l := range s.Lines {
		mark := "ok  "
		if l.Warn {
			mark = "WARN"
		}
		r.Details = append(r.Details, mark+" "+l.Text())
	}
	return r
}
