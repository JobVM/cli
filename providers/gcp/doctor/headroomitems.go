// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// The short form of gcp.quota-headroom: one row for each quota and region,
// the quotas that made jobs wait first.
//
// A skipped launch option is not a job that waited: the launcher tries the
// options of a job one after the other, and one job can skip many. The jobs
// that waited are in the events launch.skip with the reason quota_wait (no
// option fits) and quota_wait_delayed.

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/events"
	"github.com/jobvm/cli/internal/quotaforecast"
	"github.com/jobvm/cli/internal/quotaname"
	"github.com/jobvm/cli/internal/quotawire"
	"github.com/jobvm/cli/provider"
)

// quotaWaitMaxLines limits the log lines of the read of the jobs that waited.
const quotaWaitMaxLines = 2000

// quotaWaits are the jobs that waited for quota in quotawire.SkipWindow.
type quotaWaits struct {
	Known bool // the read worked
	Jobs  int  // all jobs that waited
	By    map[QuotaKey]int
	Least bool // the read stopped at its limit: there can be more
}

// text is the count of jobs: "12 jobs", "at least 12 jobs", "1 job".
func (w quotaWaits) text(n int) string {
	s := fmt.Sprintf("%d jobs", n)
	if n == 1 {
		s = "1 job"
	}
	if w.Least {
		s = "at least " + s
	}
	return s
}

// readQuotaWaits reads the jobs that waited for quota: JobVM did not try to start
// a VM, or Google refused the start. Without the second one, the headline says
// "No job waited" next to a gcp.provisioning that names a job with a full quota.
func (c *Checker) readQuotaWaits(ctx context.Context) (quotaWaits, error) {
	since := c.now().Add(-quotawire.SkipWindow)
	filter := EventFilter(c.origin(ctx), c.F.Get("JOBVM_INSTALL", c.F.Name), since, string(events.LaunchSkip)+","+string(events.LaunchFail)) +
		fmt.Sprintf(` AND jsonPayload.reason=(%q OR %q OR %q)`, events.QuotaWait, events.QuotaWaitDelayed, events.Quota)
	es, err := ReadLogs(ctx, c.API, c.F.Project, filter, quotaWaitMaxLines)
	if err != nil {
		return quotaWaits{}, err
	}
	w := quotaWaits{Known: true, By: map[QuotaKey]int{}, Least: len(es) >= quotaWaitMaxLines}
	all, seen := map[string]bool{}, map[string]bool{}
	for _, e := range es {
		r, ok := events.FromFields(e.Timestamp, e.JSONPayload)
		skip := r.Event == string(events.LaunchSkip) && (r.Reason == string(events.QuotaWait) || r.Reason == string(events.QuotaWaitDelayed))
		if !ok || r.Time.Before(since) || !skip && (r.Event != string(events.LaunchFail) || r.Reason != string(events.Quota)) {
			continue
		}
		job := r.JobID
		if job == "" {
			job = r.VM
		}
		if job == "" {
			continue
		}
		all[job] = true
		names, _ := r.Details["quotas"].(string) // "C4D_CPUS us-central1, ..."
		for _, q := range strings.Split(names, ", ") {
			if metric, region, ok := strings.Cut(q, " "); ok && !seen[job+q] {
				seen[job+q] = true
				w.By[KeyForMetric(region, metric)]++
			}
		}
	}
	w.Jobs = len(all)
	return w, nil
}

// familyQuota tells if only the machines of one family use the quota. When
// it is full, the launcher tries another family.
func familyQuota(metric string) bool {
	return strings.HasSuffix(metric, "_CPUS") && metric != preemptibleCPUs
}

// quotaRow is an item with the values that sort it.
type quotaRow struct {
	provider.Item
	jobs, skips int
}

// headroomShort sets the headline, the items, what it means and the steps of
// gcp.quota-headroom. reqs are the requests of the quotas of low and hs, and
// ds the decision for each of them.
func (c *Checker) headroomShort(r *provider.Result, fc quotaforecast.Snapshot, hs []quotawire.Hint, reqs []QuotaRequest, ds map[QuotaKey]Decision, w quotaWaits) {
	if len(reqs) == 0 {
		return
	}
	rows := headroomRows(fc, hs, reqs, ds, w, c.F.Project)
	near, asks := 0, false
	r.Items = nil
	for _, x := range rows {
		r.Items = append(r.Items, x.Item)
		if x.Severity != provider.Low {
			near++
		}
		asks = asks || x.Command != ""
	}
	quotas := func(n int, one, many string) string {
		if n == 1 {
			return "1 quota " + one
		}
		return fmt.Sprintf("%d quotas %s", n, many)
	}
	r.Steps = nil
	const lower = "Or start fewer jobs at the same time: set a lower max_vms in Terraform."
	switch {
	case w.Jobs > 0:
		r.Headline = upperText(w.text(w.Jobs)) + " waited for quota in the last 24 h"
		r.Impact = "Only these jobs started later."
		if asks {
			r.Steps = append(r.Steps, "Ask Google for more of the first quotas in the list. Each row has its command.")
		}
		r.Steps = append(r.Steps, lower)
	case near > 0:
		r.Headline = quotas(near, "is", "are") + " nearly full"
		if len(hs) > 0 && w.Known {
			r.Headline = "No job waited for quota in the last 24 h, but " + r.Headline
		} else if len(hs) > 0 {
			r.Headline = quotas(near, "is", "are") + " full at times or nearly full"
		}
		r.Impact = "When more jobs start at the same time, some can wait."
		r.Steps = append(r.Steps, "If your jobs start in time, do nothing.")
		if asks {
			r.Steps = append(r.Steps, "If you plan more jobs, ask Google for more of the first quotas in the list. Each row has its command.")
		}
		r.Steps = append(r.Steps, lower)
	default:
		r.Headline = "No job waited for quota in the last 24 h. " + upperText(quotas(len(rows), "is", "are")) + " full at times"
		if len(hs) == 0 {
			r.Headline = quotas(len(rows), "of one machine type is", "of single machine types are") + " nearly full"
		}
		r.Impact = "Your jobs start. Some use another machine type or region, which can cost more."
		r.Steps = append(r.Steps, "No action is necessary.")
		if asks {
			r.Steps = append(r.Steps, "If you want more of these machines, ask Google. Each row has its command.")
		}
	}
	var pending []string
	for _, q := range reqs {
		if id := ds[q.Key].Pending; id != "" {
			pending = append(pending, id)
		}
	}
	if len(pending) > 0 {
		r.Steps = append(r.Steps, "Google did not answer "+quotas(len(pending), "request", "requests")+" yet. See the answer: jobvm quota status")
	}
}

// headroomRows returns one row for each request, the worst first.
func headroomRows(fc quotaforecast.Snapshot, hs []quotawire.Hint, reqs []QuotaRequest, ds map[QuotaKey]Decision, w quotaWaits, project string) []quotaRow {
	lines, hints := map[QuotaKey]quotaforecast.Line{}, map[QuotaKey]quotawire.Hint{}
	for _, l := range fc.Lines {
		lines[KeyForMetric(l.Region, l.Metric)] = l
	}
	for _, h := range hs {
		hints[KeyForMetric(h.Region, h.Metric)] = h
	}
	var rows []quotaRow
	for _, q := range reqs {
		rows = append(rows, headroomRow(q, lines[q.Key], hints[q.Key], ds[q.Key], w, project))
	}
	slices.SortStableFunc(rows, func(a, b quotaRow) int {
		if d := severityRank(a.Severity) - severityRank(b.Severity); d != 0 {
			return d
		}
		if a.jobs != b.jobs {
			return b.jobs - a.jobs
		}
		if a.UsedPct != b.UsedPct {
			return b.UsedPct - a.UsedPct
		}
		return b.skips - a.skips
	})
	return rows
}

// FullQuota is a row of the table of the full quotas of the console page
// Quotas. Text is the same fact in one line.
type FullQuota struct {
	Text string
	Item provider.Item
}

// FullQuotas returns the quotas that were full or nearly full, with the values
// and the order of gcp.quota-headroom. rep is the report of the home region.
// api reads the jobs that waited and the peak of the other regions; nil: they
// are not known.
func FullQuotas(ctx context.Context, api API, f *Facts, rep *QuotaReport, use QuotaUse, now time.Time) []FullQuota {
	c := &Checker{API: api, F: f, Now: func() time.Time { return now }}
	fc := use.Forecast.Current(now)
	hs := quotawire.Hints(use.View, now)
	reqs := headroomRequests(lowRequests(fc), hs)
	if len(reqs) == 0 {
		return nil
	}
	_, _ = c.memo("quota-report "+f.Region, func() (any, error) { return rep, nil })
	reqs, _ = c.raiseToPeak(ctx, raise(reqs, rep.planned()))
	askAs(hs, reqs)
	var w quotaWaits
	if api != nil && len(hs) > 0 {
		// Without the events the rows say that the effect is not known.
		w, _ = c.readQuotaWaits(ctx)
	}
	present, ds := rep.Present(fc, use.View, now), map[QuotaKey]Decision{}
	for _, q := range reqs {
		ds[q.Key] = present.Decide(q)
	}
	texts := map[string]string{}
	for _, l := range fc.Lines {
		texts[l.Metric+" "+l.Region] = l.Text()
	}
	for _, h := range hs {
		texts[h.Metric+" "+h.Region] = h.Text()
	}
	var out []FullQuota
	for _, x := range headroomRows(fc, hs, reqs, ds, w, f.Project) {
		out = append(out, FullQuota{Text: texts[x.ID], Item: x.Item})
	}
	return out
}

// headroomRow is the row of one quota. l and h are zero when the quota is
// not in the forecast, or did not skip a launch option.
func headroomRow(q QuotaRequest, l quotaforecast.Line, h quotawire.Hint, d Decision, w quotaWaits, project string) quotaRow {
	metric, region := l.Metric, l.Region
	if metric == "" {
		metric, region = h.Metric, h.Region
	}
	unit := ""
	if u := (quotawire.Hint{Metric: metric}).Unit(); u != "" && u != "addresses" {
		unit = " " + u
	}
	x := quotaRow{jobs: w.By[q.Key], skips: h.Count, Item: provider.Item{
		Name: quotaname.Of(metric), Where: region, ID: metric + " " + region, Severity: provider.Low,
		Now: num(q.Current) + unit, Want: num(q.Value) + unit}}
	if l.Limit > 0 {
		x.UsedPct = max(0, int(math.Round(100*l.Ratio())))
	}
	if l.Warn && !familyQuota(metric) {
		x.Severity = provider.Medium
	}
	switch {
	case x.jobs > 0:
		x.Severity = provider.High
		x.Problem = upperText(w.text(x.jobs)) + " waited for this quota in the last 24 h."
	case h.Count > 0 && w.Known && w.Jobs == 0:
		x.Problem = "Full at times. The jobs took another machine or region."
	case h.Count > 0 && w.Known:
		x.Problem = "Full at times. The events name no job that waited for it."
	case h.Count > 0:
		x.Problem = "Full at times. Not known: did a job wait?"
		if x.Severity == provider.Low {
			x.Severity = provider.Medium
		}
	case x.UsedPct >= 100:
		x.Problem = "The largest use of 7 days does not fit."
	default:
		x.Problem = "The largest use of 7 days is near the limit."
	}
	switch {
	case d.Print:
		x.Command = d.Request.Command(project, "")
	case d.Pending != "":
		x.Note = "You asked Google already. There is no answer yet."
	case d.Unknown:
		x.Note = "The limit is not known now. Look at it in the Google Cloud console first."
	case d.Note != "":
		x.Note, x.Want = "Google gave more already: no request is necessary.", ""
		x.Severity = provider.Low
	}
	return x
}

func severityRank(s provider.Severity) int {
	return slices.Index([]provider.Severity{provider.High, provider.Medium, provider.Low}, s)
}

func upperText(s string) string { return strings.ToUpper(s[:1]) + s[1:] }

// windowText is a stored window ("168h0m0s") in words: "7 days".
func windowText(s string) string {
	d, err := time.ParseDuration(s)
	if err != nil {
		return s
	}
	if n := d / (24 * time.Hour); n > 1 && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d days", n)
	}
	return core.Short(d)
}

// planItems are the rows of gcp.quota: each quota that is smaller than the
// plan of the install, the ones that hold no job first.
func planItems(rep *QuotaReport, reqs []QuotaRequest, project string) []provider.Item {
	var out []provider.Item
	for _, st := range []provider.Status{provider.Fail, provider.Warn} {
		for _, l := range rep.Lines {
			if l.Status != st {
				continue
			}
			name := HeadroomMetric(l.Key)
			x := provider.Item{Name: quotaname.Of(name), Where: l.Key.Region, ID: name + " " + l.Key.Region, Severity: core.SeverityOf(st), Problem: "Not one job fits."}
			if name == "" {
				x.Name, x.ID = l.Key.Plain(), l.Key.String()
				x.Where = ""
			}
			if l.HasLimit {
				x.Now = num(l.Limit) + " " + l.Unit
			}
			if st == provider.Warn {
				x.Problem = upperText(cmp.Or(l.Note, "smaller than your plan")) + "."
			}
			for _, q := range reqs {
				if q.Key == l.Key {
					x.Want, x.Command = num(q.Value)+" "+l.Unit, q.Command(project, "")
				}
			}
			out = append(out, x)
		}
	}
	return out
}
