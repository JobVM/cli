// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// Quota limits, usage, quota preferences and QUOTA_EXCEEDED events, and
// the evaluation of the need against them. All calls here are read-only.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/pages"
	"github.com/jobvm/cli/internal/reqwork"
	"github.com/jobvm/cli/provider"
)

const quotasAPI = "https://cloudquotas.googleapis.com/v1/"

// computeService is the service of all quotas that JobVM checks.
const computeService = "compute.googleapis.com"

// QuotaLine is one quota with its need, limit, usage and result.
type QuotaLine struct {
	Demand
	Limit, Usage float64
	HasLimit     bool
	HasUsage     bool
	Unlimited    bool
	Status       provider.Status
	Note         string
	Ask          float64    // the value to request; 0: no request
	Pref         *QuotaPref // the quota preference of this quota, if any
	// AltJobs is the number of default jobs that the fallback families
	// (Demand.Alts) hold, with their limits. -1: no limit.
	AltJobs int

	peakJobs int // QuotaConfig.PeakJobs
}

// Fits returns the number of shared jobs that the limit holds, or -1
// when the quota has no shared jobs or no limit.
func (l QuotaLine) Fits() int {
	if l.PerVM <= 0 || !l.HasLimit || l.Unlimited {
		return -1
	}
	own := l.Peak - l.sharedPeak()
	return max(0, int(math.Floor((l.Limit-own)/l.PerVM)))
}

func (l QuotaLine) sharedPeak() float64 { return l.PerVM * float64(l.peakJobs) }

// QuotaPref is a Cloud Quotas quota preference (a quota request).
type QuotaPref struct {
	Name          string // projects/P/locations/global/quotaPreferences/ID
	ID            string
	QuotaID       string
	Dims          map[string]string
	Preferred     float64
	Granted       float64
	HasGranted    bool
	Reconciling   bool
	StateDetail   string
	Justification string
	CreateTime    time.Time
	UpdateTime    time.Time
}

// Key returns the quota key of the preference.
func (p QuotaPref) Key() QuotaKey {
	k := QuotaKey{ID: p.QuotaID, Region: p.Dims["region"]}
	for _, d := range []string{"vm_family", "gpu_family", "zone"} {
		if v, ok := p.Dims[d]; ok {
			k.DimName, k.DimValue = d, v
		}
	}
	return k
}

// State is "pending", "granted", "partly granted" or "denied".
func (p QuotaPref) State() string {
	detail := strings.ToLower(p.StateDetail)
	switch {
	case p.Reconciling:
		return "pending"
	case strings.Contains(detail, "denied"):
		return "denied"
	case p.HasGranted && p.Granted >= p.Preferred:
		return "granted"
	case p.HasGranted && p.Granted > 0:
		return "partly granted"
	case strings.Contains(detail, "approved"):
		return "granted"
	}
	return "unknown"
}

// QuotaEvent counts the launch errors of one kind in Cloud Logging.
type QuotaEvent struct {
	Kind  string // QUOTA_EXCEEDED, ZONE_RESOURCE_POOL_EXHAUSTED or RegionLabelWait
	Quota string // the quota ID (QUOTA_EXCEEDED); the metric (RegionLabelWait)
	// Family is the vm_family dimension of a CPUS-PER-VM-FAMILY error
	// (C4D), or "". QUOTA_EXCEEDED only.
	Family string
	Limit  string
	Count  int
	// AtLeast: the read stopped at maxQuotaLines, so there can be more.
	AtLeast bool
	Last    time.Time
	// RegionLabelWait only: the region of the label region= and
	// NeverFits (one VM needs more than the limit).
	Region    string
	NeverFits bool
}

// RegionLabelWait is the kind of a QuotaEvent for the WARN line of a job
// with the label region= that waits for quota in its region
// (server/quotagate.go; R-E5-2). The controller writes the line at most
// once in 10 minutes for each region and quota, so Count is a count of
// warnings, not of jobs.
const RegionLabelWait = "REGION_LABEL_WAIT"

// regionWaitText is the start of that WARN line.
const regionWaitText = "the label region= keeps the job in a region with no free quota"

// QuotaReport is the result of ReadQuotas.
type QuotaReport struct {
	Project   string
	Need      *QuotaNeed
	Lines     []QuotaLine
	Prefs     []QuotaPref
	PrefErr   error
	InfoErr   error // the Cloud Quotas API could not be read
	Events    []QuotaEvent
	EventsErr error
	Since     time.Duration
	Status    provider.Status
	// GPUsAllRegions is the GPUS_ALL_REGIONS limit (HasGPULimit: read).
	// A new project has 0: no gpu= job can start (finding 16 of
	// a study).
	GPUsAllRegions float64
	HasGPULimit    bool

	seen []QuotaRequest // SetUse
}

type computeQuota struct {
	Metric string  `json:"metric"`
	Limit  float64 `json:"limit"`
	Usage  float64 `json:"usage"`
}

type quotaInfo struct {
	QuotaID         string `json:"quotaId"`
	DimensionsInfos []struct {
		Dimensions          map[string]string `json:"dimensions"`
		ApplicableLocations []string          `json:"applicableLocations"`
		Details             struct {
			Value *json.Number `json:"value"`
		} `json:"details"`
	} `json:"dimensionsInfos"`
}

// limitFor finds the value of the most specific dimensions entry that
// applies to the key. ok is false when no entry applies.
func (qi *quotaInfo) limitFor(k QuotaKey) (float64, bool) {
	want := k.Dims()
	for _, d := range qi.DimensionsInfos {
		match := true
		for dk, dv := range d.Dimensions {
			if want[dk] != dv {
				match = false
				break
			}
		}
		if !match {
			continue
		}
		if _, hasRegion := d.Dimensions["region"]; k.Region != "" && !hasRegion {
			found := false
			for _, l := range d.ApplicableLocations {
				if l == k.Region {
					found = true
					break
				}
			}
			if !found {
				continue
			}
		}
		if d.Details.Value == nil {
			return 0, true // no value: no quota
		}
		v, err := d.Details.Value.Float64()
		if err != nil {
			return 0, false
		}
		return v, true
	}
	return 0, false
}

// QuotaReader reads limits, usage and preferences.
type QuotaReader struct {
	API     API
	Project string
	Service string // the Cloud Run service for the events; "" skips them
	Now     func() time.Time
	Since   time.Duration // event window; 0: 24h
}

// Read reads everything that the need refers to and evaluates it. It makes
// the calls at the same time: give it an API that limits them (ShareReads).
func (r *QuotaReader) Read(ctx context.Context, need *QuotaNeed) (*QuotaReport, error) {
	rep := &QuotaReport{Project: r.Project, Need: need, Since: r.Since}
	if rep.Since == 0 {
		rep.Since = 24 * time.Hour
	}
	compute := map[string]map[string]computeQuota{} // region ("" global) -> metric -> quota
	regions := map[string]bool{}
	keys := map[QuotaKey]bool{}
	for _, d := range need.Demands {
		regions[d.Key.Region] = true
		keys[d.Key] = true
		for _, a := range d.Alts {
			regions[a.Key.Region] = true
			keys[a.Key] = true
		}
	}
	var wg sync.WaitGroup
	defer wg.Wait() // also when a read fails
	wg.Go(func() {
		rep.PrefErr = reqwork.Catch("the read of the quota preferences", func() (err error) {
			rep.Prefs, err = ListQuotaPrefs(ctx, r.API, r.Project)
			return err
		})
	})
	if r.Service != "" {
		now := time.Now()
		if r.Now != nil {
			now = r.Now()
		}
		wg.Go(func() {
			rep.EventsErr = reqwork.Catch("the read of the quota errors", func() (err error) {
				rep.Events, err = QuotaEvents(ctx, r.API, r.Project, r.Service, now.Add(-rep.Since))
				return err
			})
		})
	}
	names := slices.Sorted(maps.Keys(regions))
	answers := make([]struct {
		Quotas []computeQuota `json:"quotas"`
	}, len(names))
	errs := parallel(len(names), func(i int) error {
		u := computeAPI + "projects/" + r.Project
		if names[i] != global {
			u += "/regions/" + names[i]
		}
		return r.API.Get(ctx, u, &answers[i])
	})
	for i, reg := range names {
		if errs[i] != nil {
			return nil, fmt.Errorf("read compute quotas (%s): %w", cmp.Or(reg, "global"), errs[i])
		}
		m := map[string]computeQuota{}
		for _, q := range answers[i].Quotas {
			m[q.Metric] = q
		}
		compute[reg] = m
		if q, ok := m["GPUS_ALL_REGIONS"]; ok && reg == global {
			rep.GPUsAllRegions, rep.HasGPULimit = q.Limit, true
		}
	}
	// The quotas that Compute Engine does not give come from Cloud Quotas.
	inCompute := func(k QuotaKey) (computeQuota, bool) {
		metric := QuotaMetricFor(k.ID)
		q, ok := compute[k.Region][metric]
		return q, ok && metric != "" && k.DimName == ""
	}
	fromInfo := map[string]bool{}
	for k := range keys {
		if _, ok := inCompute(k); !ok {
			fromInfo[k.ID] = true
		}
	}
	ids := slices.Sorted(maps.Keys(fromInfo))
	read := make([]quotaInfo, len(ids))
	errs = parallel(len(ids), func(i int) error {
		return r.API.Get(ctx, fmt.Sprintf("%sprojects/%s/locations/global/services/%s/quotaInfos/%s", quotasAPI, r.Project, computeService, ids[i]), &read[i])
	})
	infos := map[string]*quotaInfo{}
	for i, id := range ids {
		if errs[i] == nil {
			infos[id] = &read[i]
		} else if rep.InfoErr == nil {
			rep.InfoErr = errs[i]
		}
	}
	type lim struct {
		limit, usage       float64
		hasLimit, hasUsage bool
	}
	limits := map[QuotaKey]lim{}
	for k := range keys {
		var l lim
		if q, ok := inCompute(k); ok {
			l = lim{q.Limit, q.Usage, true, true}
		} else if qi := infos[k.ID]; qi != nil {
			l.limit, l.hasLimit = qi.limitFor(k)
		}
		limits[k] = l
	}
	wg.Wait() // the preferences and the events
	prefs := map[QuotaKey]*QuotaPref{}
	for i := range rep.Prefs {
		prefs[rep.Prefs[i].Key()] = &rep.Prefs[i]
	}
	for _, d := range need.Demands {
		l := limits[d.Key]
		line := QuotaLine{Demand: d, Limit: l.limit, Usage: l.usage, HasLimit: l.hasLimit, HasUsage: l.hasUsage, Pref: prefs[d.Key]}
		line.peakJobs = need.Config.PeakJobs
		altOK := ""
		seen := map[QuotaKey]bool{d.Key: true}
		for _, a := range d.Alts {
			al := limits[a.Key]
			if !al.hasLimit || seen[a.Key] || a.Amount <= 0 {
				continue
			}
			seen[a.Key] = true
			if al.limit < 0 || al.limit > 1e15 {
				line.AltJobs = -1
			} else if line.AltJobs >= 0 {
				line.AltJobs += int(math.Floor(al.limit / a.Amount))
			}
			if altOK == "" && (al.limit < 0 || al.limit >= a.Amount) {
				altOK = a.Key.String()
			}
		}
		evaluate(&line, altOK)
		rep.Lines = append(rep.Lines, line)
	}
	rep.Status = provider.Pass
	for _, l := range rep.Lines {
		if l.Status != provider.Skip {
			rep.Status = core.Worse(rep.Status, l.Status)
		}
	}
	return rep, nil
}

// parallel calls fn(0) to fn(n-1) at the same time, waits for all, and
// returns their errors.
func parallel(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { errs[i] = reqwork.Catch("the read of a quota", func() error { return fn(i) }) })
	}
	wg.Wait()
	return errs
}

// evaluate sets the status, the note and the value to ask for.
// altOK names a fallback family quota that holds one default job.
func evaluate(l *QuotaLine, altOK string) {
	isPreemptible := strings.HasPrefix(l.Key.ID, "PREEMPTIBLE-")
	switch {
	case !l.HasLimit:
		l.Status, l.Note = provider.Skip, "limit not read"
		return
	case l.Limit < 0 || l.Limit > 1e15:
		l.Unlimited = true
		l.Status, l.Note = provider.Pass, "no limit"
		return
	case isPreemptible && l.Limit == 0:
		l.Status, l.Note = provider.Pass, "limit 0: spot VMs use the normal quotas"
		return
	}
	l.Status = provider.Pass
	var notes []string
	switch {
	case l.PerJob > 0 && l.Limit < l.PerJob && altOK == "":
		l.Status = provider.Fail
		notes = append(notes, fmt.Sprintf("one default job needs %s", num(l.PerJob)))
	case l.PerJob > 0 && l.Limit < l.PerJob:
		l.Status = provider.Warn
		notes = append(notes, "too small for one default job; the launcher falls back to "+altOK)
	case l.Limit < l.Peak && l.fallbackHolds():
		// The first default family in the home region holds fewer than
		// the peak (max_vms). The launcher starts the rest in the fallback
		// families, so no job waits. But these jobs get a family that
		// costs more per unit of work: WARN, and ask for the peak
		// (operator decision 2026-11-28, docs/quotas.md).
		l.Status = provider.Warn
		notes = append(notes, fmt.Sprintf("the first default family fits %d of %d jobs; the fallback families hold the rest", max(0, l.Fits()), l.peakJobs))
		l.Ask = math.Ceil(l.Peak)
	case l.Limit < l.Peak:
		l.Status = provider.Warn
	}
	if l.Limit < l.Peak && l.Ask == 0 {
		if f := l.Fits(); f >= 0 {
			notes = append(notes, fmt.Sprintf("fits %d of %d jobs", f, l.peakJobs))
		} else {
			notes = append(notes, "below the peak")
		}
		l.Ask = math.Ceil(l.Peak)
	}
	if l.HasUsage && l.PerJob > 0 && l.Limit-l.Usage < l.PerJob && l.Status == provider.Pass {
		l.Status = provider.Warn
		notes = append(notes, "full now")
	}
	if p := l.Pref; p != nil && p.State() == "pending" {
		notes = append(notes, fmt.Sprintf("request for %s pending", num(p.Preferred)))
		if p.Preferred >= l.Ask {
			l.Ask = 0
		}
	}
	l.Note = strings.Join(notes, "; ")
}

// fallbackHolds tells that the limit and the fallback families together
// hold the peak of the shared jobs.
func (l QuotaLine) fallbackHolds() bool {
	if l.AltJobs < 0 && len(l.Alts) > 0 {
		return true
	}
	if l.AltJobs <= 0 || l.PerVM <= 0 {
		return false
	}
	return max(0, l.Fits())+l.AltJobs >= l.peakJobs
}

// Text is one detail line: "N2D-CPUS us-central1: need 20 vCPU (1 job: 2), limit 16, used 16: fits 8 of 10 jobs".
func (l QuotaLine) Text() string {
	s := fmt.Sprintf("%s: need %s %s", l.Key, num(l.Peak), l.Unit)
	if l.PerJob > 0 {
		s += fmt.Sprintf(" (1 job: %s)", num(l.PerJob))
	}
	switch {
	case !l.HasLimit:
		s += ", limit unknown"
	case l.Unlimited:
		s += ", no limit"
	default:
		s += ", limit " + num(l.Limit)
	}
	if l.HasUsage {
		s += ", used " + num(l.Usage)
	}
	if l.Note != "" {
		s += ": " + l.Note
	}
	return s
}

// ListQuotaPrefs lists the Compute Engine quota preferences of the project.
func ListQuotaPrefs(ctx context.Context, api API, project string) ([]QuotaPref, error) {
	var out []QuotaPref
	err := pages.Each(20, func(tok string) (string, error) {
		u := quotasAPI + "projects/" + project + "/locations/global/quotaPreferences?pageSize=100"
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		var page struct {
			QuotaPreferences []struct {
				Name          string            `json:"name"`
				Service       string            `json:"service"`
				QuotaID       string            `json:"quotaId"`
				Dimensions    map[string]string `json:"dimensions"`
				Reconciling   bool              `json:"reconciling"`
				Justification string            `json:"justification"`
				CreateTime    time.Time         `json:"createTime"`
				UpdateTime    time.Time         `json:"updateTime"`
				QuotaConfig   struct {
					PreferredValue string `json:"preferredValue"`
					GrantedValue   string `json:"grantedValue"`
					StateDetail    string `json:"stateDetail"`
				} `json:"quotaConfig"`
			} `json:"quotaPreferences"`
			Next string `json:"nextPageToken"`
		}
		if err := api.Get(ctx, u, &page); err != nil {
			return "", err
		}
		for _, p := range page.QuotaPreferences {
			if p.Service != computeService {
				continue
			}
			q := QuotaPref{Name: p.Name, ID: p.Name[strings.LastIndex(p.Name, "/")+1:], QuotaID: p.QuotaID, Dims: p.Dimensions,
				Reconciling: p.Reconciling, StateDetail: p.QuotaConfig.StateDetail, Justification: p.Justification,
				CreateTime: p.CreateTime, UpdateTime: p.UpdateTime}
			q.Preferred, _ = strconv.ParseFloat(p.QuotaConfig.PreferredValue, 64)
			if g, err := strconv.ParseFloat(p.QuotaConfig.GrantedValue, 64); err == nil {
				q.Granted, q.HasGranted = g, true
			}
			if q.Dims == nil {
				q.Dims = map[string]string{}
			}
			out = append(out, q)
		}
		return page.Next, nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].UpdateTime.After(out[j].UpdateTime) })
	return out, nil
}

var (
	reLimitName = regexp.MustCompile(`limit_name:\\?"([A-Za-z0-9-]+)\\?"`)
	reLimit     = regexp.MustCompile(`Limit: ([0-9.]+)`)
	reQuotaName = regexp.MustCompile(`Quota '([A-Z0-9_]+)' exceeded`)
	// reVMFamily finds the vm_family dimension of the quota error:
	// dimensions:{key:"vm_family"  value:"C4D"} (dev project, 2026-11-28).
	reVMFamily = regexp.MustCompile(`key:\\?"vm_family\\?"\s+value:\\?"([A-Za-z0-9]+)\\?"`)
	reInRegion = regexp.MustCompile(`exceeded\.\s+Limit: [0-9.]+ in region ([a-z0-9-]+)`)
)

// quotaEventsFilter is the Cloud Logging filter of QuotaEvents. The texts
// between quotes are a search in all fields of all lines, so Cloud
// Logging reads each line of the service in the period. The filter
// leaves out the two largest groups of lines, which can never be a quota
// event (quotaText):
//   - a request line of Cloud Run has no message, only the request. A
//     stranger can put QUOTA_EXCEEDED in the URL;
//   - a job.timeline event has the fixed message "event job.timeline"
//     and no field err.
//
// A line without the field event stays: NOT is true for it. On a test
// install, both filters gave the same 382 entries, and the time of the
// search went from 8.9 s to 4.0 s (median of 5, 2026-12-22).
func quotaEventsFilter(project, service string, since time.Time) string {
	return fmt.Sprintf(`resource.type="cloud_run_revision" AND resource.labels.service_name=%q AND ("QUOTA_EXCEEDED" OR "ZONE_RESOURCE_POOL_EXHAUSTED" OR %q) AND timestamp>=%q AND NOT logName=%q AND NOT jsonPayload.event=%q`,
		service, regionWaitText, since.UTC().Format(time.RFC3339), "projects/"+project+"/logs/run.googleapis.com%2Frequests", string(events.JobTimeline))
}

// quotaText is the text of a log line that can name a quota error: the
// message and the field err. It is "" for a request line.
func quotaText(e LogEntry) string {
	if e.HTTPRequest != nil && e.TextPayload == "" && e.JSONPayload["message"] == nil {
		return ""
	}
	t := e.Text()
	if er, ok := e.JSONPayload["err"].(string); ok && !strings.Contains(t, er) {
		t += " " + er
	}
	return t
}

// maxQuotaLines is the largest number of log lines that QuotaEvents reads.
const maxQuotaLines = 2000

// QuotaEvents counts the QUOTA_EXCEEDED and ZONE_RESOURCE_POOL_EXHAUSTED
// launch errors of the controller in Cloud Logging since the given time.
func QuotaEvents(ctx context.Context, api API, project, service string, since time.Time) ([]QuotaEvent, error) {
	es, err := ReadLogs(ctx, api, project, quotaEventsFilter(project, service, since), maxQuotaLines)
	if err != nil {
		return nil, err
	}
	by := map[string]*QuotaEvent{}
	var order []string
	for _, e := range es {
		t := quotaText(e)
		ev := QuotaEvent{}
		switch {
		case strings.Contains(t, regionWaitText):
			ev.Kind = RegionLabelWait
			str := func(k string) string {
				v, _ := e.JSONPayload[k].(string)
				return core.Trunc(v, 40)
			}
			ev.Region, ev.Quota = str("region_label"), str("quota")
			ev.NeverFits, _ = e.JSONPayload["never_fits"].(bool)
			if l, ok := e.JSONPayload["limit"].(float64); ok {
				ev.Limit = num(l)
			}
		case strings.Contains(t, "QUOTA_EXCEEDED"):
			ev.Kind = "QUOTA_EXCEEDED"
			if m := reLimitName.FindStringSubmatch(t); m != nil {
				ev.Quota = m[1]
			} else if m := reQuotaName.FindStringSubmatch(t); m != nil {
				ev.Quota = metricQuotaID(m[1], "x")
			}
			if m := reLimit.FindStringSubmatch(t); m != nil {
				if v, err := strconv.ParseFloat(m[1], 64); err == nil {
					ev.Limit = num(v)
				}
			}
			if strings.HasPrefix(ev.Quota, "CPUS-PER-VM-FAMILY") {
				// One quota ID for many families: the family and the
				// region tell which limit was full.
				if m := reVMFamily.FindStringSubmatch(t); m != nil {
					ev.Family = strings.ToUpper(m[1])
				}
				if m := reInRegion.FindStringSubmatch(t); m != nil {
					ev.Region = m[1]
				}
			}
		case strings.Contains(t, "ZONE_RESOURCE_POOL_EXHAUSTED"):
			ev.Kind = "ZONE_RESOURCE_POOL_EXHAUSTED"
		default:
			continue
		}
		k := ev.Kind + "|" + ev.Quota + "|" + ev.Family + "|" + ev.Region
		x := by[k]
		if x == nil {
			x = &ev
			by[k] = x
			order = append(order, k)
		}
		x.Count++
		if e.Timestamp.After(x.Last) {
			x.Last = e.Timestamp
		}
	}
	var out []QuotaEvent
	for _, k := range order {
		by[k].AtLeast = len(es) >= maxQuotaLines
		out = append(out, *by[k])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Count > out[j].Count })
	return out, nil
}

// times is the count for the report.
func (e QuotaEvent) times() string {
	if e.AtLeast {
		return fmt.Sprintf("at least %dx", e.Count)
	}
	return fmt.Sprintf("%dx", e.Count)
}

// Text is one line for the report.
func (e QuotaEvent) Text(now time.Time) string {
	if e.Kind == "QUOTA_EXCEEDED" {
		s := fmt.Sprintf("%s QUOTA_EXCEEDED %s", e.times(), cmp.Or(e.Quota, "(quota not named)"))
		if e.Family != "" {
			s += " vm_family=" + e.Family
		}
		if e.Region != "" {
			s += " in " + e.Region
		}
		if e.Limit != "" {
			s += " (limit " + e.Limit + ")"
		}
		s += ", last " + core.Short(now.Sub(e.Last)) + " ago"
		if e.Family != "" {
			// The quota of the family, not the CPUS quota of the region:
			// a request needs the dimension vm_family.
			k := QuotaKey{ID: e.Quota, Region: e.Region, DimName: vmFamily, DimValue: e.Family}
			s += fmt.Sprintf(" (the quota of the %s family; the quota view and the controller logs name it %s_CPUS; "+
				"ask for more with --quota-id=%s --dimensions=%s, or use another family)", e.Family, e.Family, k.ID, k.DimsFlag())
		}
		return s
	}
	if e.Kind == RegionLabelWait {
		s := fmt.Sprintf("%s a job with region=%s waited for %s", e.times(), cmp.Or(e.Region, "?"), cmp.Or(e.Quota, "a quota"))
		if e.Limit != "" {
			s += " (limit " + e.Limit + ")"
		}
		if e.NeverFits {
			s += "; one VM needs more than the limit, so the job never starts there"
		}
		return s + ", last " + core.Short(now.Sub(e.Last)) + " ago (overflow_regions do not take a region= job; ask for more quota in that region, use a smaller shape, or remove region=)"
	}
	return fmt.Sprintf("%s ZONE_RESOURCE_POOL_EXHAUSTED (a zone had no capacity; not a quota), last %s ago", e.times(), core.Short(now.Sub(e.Last)))
}
