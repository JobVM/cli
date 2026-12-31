// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cost

// The real cost per job: the billing export rows of each job (VM label
// provider.LabelJob) joined with the estimate lines of the same job. The
// billing export comes late (hours to a day, docs/cost-reporting.md), so
// only "settled" jobs count in the error: jobs that ended some time
// before the newest export.

import (
	"encoding/json"
	"fmt"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"math"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jobvm/cli/provider"
)

// ByJob groups a real cost report by job (jobvm cost --real --by job).
const ByJob = "job"

// DefaultSettle is the time between the end of a job and the newest
// billing export, after which the export has all rows of the job.
const DefaultSettle = 24 * time.Hour

// ErrorWarn is the error ratio of the estimate above which the doctor
// warns (gcp.cost-accuracy).
const ErrorWarn = 0.25

// RealRow is one group of a real cost report.
type RealRow struct {
	Key string `json:"key"`
	// Jobs are the settled jobs with an estimate and billing rows.
	Jobs        int     `json:"jobs"`
	EstimateUSD float64 `json:"estimate_usd"`
	RealUSD     float64 `json:"real_usd"`
	// Error is (estimate - real) / real of the settled jobs; nil when the
	// real cost is 0 or there is no settled job.
	Error *float64 `json:"error,omitempty"`
	// Pending are jobs that ended after the settle cutoff: the export can
	// still add rows for them.
	Pending int `json:"pending"`
	// NoBilling are settled jobs with an estimate and no billing rows (for
	// example a VM of an older controller without the job label).
	NoBilling int `json:"no_billing"`
	// BillingOnly is the real cost of jobs without an estimate line in the
	// period (for example cost rows of VMs without the job label).
	BillingOnly    float64 `json:"billing_only_usd"`
	BillingOnlyJob int     `json:"billing_only_jobs"`
}

// RealReport is the output of jobvm cost --real.
type RealReport struct {
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
	By     string    `json:"by"`
	Repo   string    `json:"repo,omitempty"`
	Total  RealRow   `json:"total"`
	Rows   []RealRow `json:"rows"`
	Settle string    `json:"settle"`
	// LastExport is the newest export time of all billing rows. Zero: no rows.
	LastExport time.Time `json:"last_export,omitzero"`
	// Cutoff is LastExport minus the settle time. Jobs that ended later
	// are pending.
	Cutoff   time.Time `json:"cutoff,omitzero"`
	DataFrom time.Time `json:"data_from,omitzero"` // Report.DataFrom: the estimates
	Currency string    `json:"currency,omitempty"` // of the billing account
	Notes    []string  `json:"notes,omitempty"`
}

// NormLabel writes a value in the form of a GCE label value: lowercase,
// [a-z0-9_-], other characters as "_", 63 characters at most (the
// launcher labelValue).
func NormLabel(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > 63 {
		out = out[:63]
	}
	return out
}

// normRepoLabel writes owner/name in the form owner-label/name-label.
func normRepoLabel(repo string) string {
	o, n, ok := strings.Cut(repo, "/")
	if !ok {
		return NormLabel(repo)
	}
	return NormLabel(o) + "/" + NormLabel(n)
}

type jobSum struct {
	repo, workflow string
	day            string
	end            time.Time // the VM delete (estimate) or the last usage hour (billing)
	est            float64
	hasEst         bool
	real           float64
	hasReal        bool
}

func realKey(by string, j *jobSum, id string) string {
	switch by {
	case ByWorkflow:
		return orNone(j.repo) + " " + orNone(j.workflow)
	case ByDay:
		return j.day
	case ByJob:
		return orNone(id)
	}
	return orNone(j.repo)
}

// BuildReal joins the estimate lines and the real cost rows by job ID.
// by is repo, workflow, day or job. settle is the time after the end of a
// job that the export needs for all its rows (0: DefaultSettle).
func BuildReal(recs []provider.CostRecord, real []provider.RealCost, by, repo string, since, until time.Time, settle time.Duration) (RealReport, error) {
	switch by {
	case "", ByRepo:
		by = ByRepo
	case ByWorkflow, ByDay, ByJob:
	default:
		return RealReport{}, fmt.Errorf("cost: --by must be repo, workflow, day or job, not %q", by)
	}
	if settle <= 0 {
		settle = DefaultSettle
	}
	rep := RealReport{Since: since, Until: until, By: by, Repo: repo, Settle: settle.String(), Rows: []RealRow{}}
	want := ""
	if repo != "" {
		want = normRepoLabel(repo)
	}
	jobs := map[string]*jobSum{}
	var noJob []*jobSum // billing rows without the job label: one entry each
	for _, r := range recs {
		r = r.ByMadeFor() // the job label of the bill
		if r.Time.Before(since) || r.Job == "" {
			continue
		}
		rl := normRepoLabel(r.Repo)
		if want != "" && rl != want {
			continue
		}
		j := jobs[r.Job]
		if j == nil {
			j = &jobSum{repo: rl, workflow: NormLabel(r.Workflow), day: r.Time.UTC().Format(time.DateOnly)}
			jobs[r.Job] = j
		}
		j.est += r.USD
		j.hasEst = true
		if r.Time.After(j.end) {
			j.end = r.Time
		}
	}
	for _, b := range real {
		if want != "" && b.Repo != want {
			continue
		}
		if b.LastExport.After(rep.LastExport) {
			rep.LastExport = b.LastExport
		}
		if b.Currency != "" {
			rep.Currency = b.Currency
		}
		if b.Job == "" {
			noJob = append(noJob, &jobSum{repo: b.Repo, workflow: b.Workflow, day: b.Start.UTC().Format(time.DateOnly),
				end: b.End, real: b.USD, hasReal: true})
			continue
		}
		j := jobs[b.Job]
		if j == nil {
			j = &jobSum{repo: b.Repo, workflow: b.Workflow, day: b.Start.UTC().Format(time.DateOnly), end: b.End}
			jobs[b.Job] = j
		}
		j.real += b.USD
		j.hasReal = true
	}
	if !rep.LastExport.IsZero() {
		rep.Cutoff = rep.LastExport.Add(-settle)
	}
	rows := map[string]*RealRow{}
	get := func(k string) *RealRow {
		if rows[k] == nil {
			rows[k] = &RealRow{Key: k}
		}
		return rows[k]
	}
	add := func(id string, j *jobSum) {
		row := get(realKey(by, j, id))
		for _, x := range []*RealRow{row, &rep.Total} {
			switch {
			case !j.hasEst:
				x.BillingOnly += j.real
				x.BillingOnlyJob++
			case rep.Cutoff.IsZero() || j.end.After(rep.Cutoff):
				x.Pending++
			case !j.hasReal:
				x.NoBilling++
			default:
				x.Jobs++
				x.EstimateUSD += j.est
				x.RealUSD += j.real
			}
		}
	}
	for id, j := range jobs {
		add(id, j)
	}
	for _, j := range noJob {
		add("", j)
	}
	for _, r := range rows {
		r.Error = errRatio(r.EstimateUSD, r.RealUSD, r.Jobs)
		rep.Rows = append(rep.Rows, *r)
	}
	rep.Total.Key = "total"
	rep.Total.Error = errRatio(rep.Total.EstimateUSD, rep.Total.RealUSD, rep.Total.Jobs)
	slices.SortFunc(rep.Rows, func(a, b RealRow) int {
		if by == ByDay {
			return strings.Compare(a.Key, b.Key)
		}
		if c := -cmpFloat(a.RealUSD+a.BillingOnly, b.RealUSD+b.BillingOnly); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	switch {
	case len(real) == 0:
		rep.Notes = append(rep.Notes, "no billing rows in this period: the billing export is late (hours to a day), not on, or the VMs have no job label yet (controller older than the label jobvm-job)")
	case rep.Total.Jobs == 0 && rep.Total.Pending > 0:
		rep.Notes = append(rep.Notes, fmt.Sprintf("all %d jobs are pending: they ended after %s (newest export %s minus %s)",
			rep.Total.Pending, rep.Cutoff.UTC().Format("2006-01-02 15:04"), rep.LastExport.UTC().Format("2006-01-02 15:04"), settle))
	}
	if rep.Currency != "" && rep.Currency != "USD" {
		rep.Notes = append(rep.Notes, "the billing account currency is "+rep.Currency+"; the real cost is converted to USD with the currency_conversion_rate of each export row")
	}
	return rep, nil
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func errRatio(est, real float64, jobs int) *float64 {
	if jobs == 0 || real <= 0 || math.IsNaN(est) || math.IsInf(est, 0) || math.IsNaN(real) || math.IsInf(real, 0) {
		return nil
	}
	v := (est - real) / real
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

// Lag is the time from the newest export to now; 0 without rows.
func (r RealReport) Lag() time.Duration {
	if r.LastExport.IsZero() {
		return 0
	}
	return r.Until.Sub(r.LastExport)
}

// WriteJSON prints the report as JSON.
func (r RealReport) WriteJSON(w io.Writer) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(r)
}

// PctText formats an error ratio as a signed percent, or "-".
func PctText(v *float64) string {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) {
		return "-"
	}
	return fmt.Sprintf("%+.1f%%", 100**v)
}

// WriteText prints the report as a table.
func (r RealReport) WriteText(w io.Writer) error {
	fmt.Fprintf(w, "jobvm cost --real: %s to %s, by %s", r.Since.UTC().Format("2006-01-02 15:04"), r.Until.UTC().Format("2006-01-02 15:04 MST"), r.By)
	if r.Repo != "" {
		fmt.Fprintf(w, ", repo %s", r.Repo)
	}
	fmt.Fprintln(w)
	if r.LastExport.IsZero() {
		fmt.Fprintln(w, "billing export: no rows")
	} else {
		fmt.Fprintf(w, "billing export: newest row exported %s (%s ago); jobs that ended after %s are pending (settle %s)\n",
			r.LastExport.UTC().Format("2006-01-02 15:04"), r.Lag().Round(time.Minute), r.Cutoff.UTC().Format("2006-01-02 15:04"), r.Settle)
	}
	if !r.DataFrom.IsZero() {
		fmt.Fprintf(w, "note: not complete. The period has too many cost lines, so the estimates start at %s. The real cost of older jobs is in \"billing only\". Use a shorter --since.\n",
			r.DataFrom.UTC().Format("2006-01-02 15:04 MST"))
	}
	for _, n := range r.Notes {
		fmt.Fprintln(w, "note: "+n)
	}
	tw := texttable.New(w, tabwriter.AlignRight)
	fmt.Fprintln(tw, "group\tjobs\testimate USD\treal USD\terror\tpending\tno billing\tbilling only USD\t")
	line := func(x RealRow) {
		fmt.Fprintf(tw, "%s\t%d\t%.4f\t%.4f\t%s\t%d\t%d\t%.4f\t\n", x.Key, x.Jobs, x.EstimateUSD, x.RealUSD, PctText(x.Error), x.Pending, x.NoBilling, x.BillingOnly)
	}
	for _, x := range r.Rows {
		line(x)
	}
	line(r.Total)
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Fprintln(w, "error = (estimate - real) / real of the settled jobs with both; a negative error: the estimate is low")
	fmt.Fprintln(w, "real: the cost of the resources with the job label (VM, disks, external IP, network); a boot disk without labels and the shared part of the install are not in it")
	return nil
}
