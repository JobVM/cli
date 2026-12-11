// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cost

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jobvm/cli/provider"
)

// Group keys of a report (jobvm cost --by).
const (
	ByRepo     = "repo"
	ByWorkflow = "workflow"
	ByDay      = "day"
)

// Row is the sum of one group.
type Row struct {
	Key       string  `json:"key"`
	Jobs      int     `json:"jobs"`
	VMHours   float64 `json:"vm_hours"`
	USD       float64 `json:"estimate_usd"`
	GitHubUSD float64 `json:"github_usd"`
	SavingUSD float64 `json:"saving_usd"`
	// BillingUSD is the real cost from the billing export; nil without one.
	BillingUSD *float64 `json:"billing_usd,omitempty"`
}

// Report is the output of jobvm cost.
type Report struct {
	Since    time.Time `json:"since"`
	Until    time.Time `json:"until"`
	By       string    `json:"by"`
	Repo     string    `json:"repo,omitempty"`
	Total    Row       `json:"total"`
	Rows     []Row     `json:"rows"`
	Billing  bool      `json:"billing"`            // billing rows were read
	Currency string    `json:"currency,omitempty"` // of the billing rows
	// NoEquivalent counts the jobs without a GitHub-hosted equivalent
	// (for example more than 96 vCPUs); their GitHub price is 0.
	NoEquivalent int `json:"no_github_equivalent"`
	// UnusedVMs counts the records of VMs that ran no job (an idle
	// runner, the other VM of a hedge pair; provider.CostRecord.Unused).
	// Their VM cost is in
	// the rows, but they are not jobs and have no GitHub-hosted price.
	UnusedVMs int    `json:"unused_vms,omitempty"`
	Note      string `json:"note,omitempty"`
}

// Key returns the group key of a record.
func Key(by string, r provider.CostRecord) string {
	switch by {
	case ByWorkflow:
		return orNone(NormRepo(r.Repo)) + " " + orNone(r.Workflow)
	case ByDay:
		return r.Time.UTC().Format(time.DateOnly)
	}
	return orNone(NormRepo(r.Repo))
}

// NormRepo writes owner/name in the form of the VM labels (lowercase,
// [a-z0-9_-], other characters as "_"), so that estimate lines and billing
// rows of one repository get the same key.
func NormRepo(repo string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(repo) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-', r == '/':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func billingKey(by string, b provider.BillingRow) string {
	switch by {
	case ByWorkflow:
		return orNone(NormRepo(b.Repo)) + " " + orNone(b.Workflow)
	case ByDay:
		return b.Day
	}
	return orNone(NormRepo(b.Repo))
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// Build makes a report. repo filters the records and billing rows
// (owner/name); billing may be nil.
func Build(recs []provider.CostRecord, billing []provider.BillingRow, by, repo string, since, until time.Time) (Report, error) {
	switch by {
	case "", ByRepo:
		by = ByRepo
	case ByWorkflow, ByDay:
	default:
		return Report{}, fmt.Errorf("cost: --by must be repo, workflow or day, not %q", by)
	}
	rep := Report{Since: since, Until: until, By: by, Repo: repo, Billing: billing != nil, Rows: []Row{}}
	rows := map[string]*Row{}
	get := func(k string) *Row {
		if rows[k] == nil {
			rows[k] = &Row{Key: k}
		}
		return rows[k]
	}
	for _, r := range recs {
		if repo != "" && NormRepo(r.Repo) != NormRepo(repo) {
			continue
		}
		if r.Time.Before(since) {
			continue
		}
		row := get(Key(by, r))
		if r.Unused {
			for _, x := range []*Row{row, &rep.Total} {
				x.VMHours += r.Seconds / 3600
				x.USD += r.USD
			}
			rep.UnusedVMs++
			continue
		}
		for _, x := range []*Row{row, &rep.Total} {
			x.Jobs++
			x.VMHours += r.Seconds / 3600
			x.USD += r.USD
			x.GitHubUSD += r.GitHubUSD
		}
		if r.GitHubUSD == 0 {
			rep.NoEquivalent++
		}
	}
	if billing != nil {
		var total float64
		for _, b := range billing {
			if repo != "" && NormRepo(b.Repo) != NormRepo(repo) {
				continue
			}
			row := get(billingKey(by, b))
			v := b.USD
			if row.BillingUSD != nil {
				v += *row.BillingUSD
			}
			row.BillingUSD = &v
			total += b.USD
			if b.Currency != "" {
				rep.Currency = b.Currency
			}
		}
		rep.Total.BillingUSD = &total
	}
	for _, r := range rows {
		r.SavingUSD = r.GitHubUSD - r.USD
		rep.Rows = append(rep.Rows, *r)
	}
	rep.Total.SavingUSD = rep.Total.GitHubUSD - rep.Total.USD
	slices.SortFunc(rep.Rows, func(a, b Row) int {
		if by == ByDay {
			return strings.Compare(a.Key, b.Key)
		}
		switch {
		case a.USD > b.USD:
			return -1
		case a.USD < b.USD:
			return 1
		}
		return strings.Compare(a.Key, b.Key)
	})
	if rep.Total.Jobs == 0 && rep.UnusedVMs == 0 {
		rep.Note = "no cost lines in this period: the controller writes one line per job when it deletes the VM (version with the cost estimate)"
	}
	return rep, nil
}

// WriteJSON prints the report as JSON.
func (r Report) WriteJSON(w io.Writer) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(r)
}

// WriteText prints the report as a table.
func (r Report) WriteText(w io.Writer) error {
	fmt.Fprintf(w, "jobvm cost: %s to %s, by %s", r.Since.UTC().Format("2006-01-02 15:04"), r.Until.UTC().Format("2006-01-02 15:04 MST"), r.By)
	if r.Repo != "" {
		fmt.Fprintf(w, ", repo %s", r.Repo)
	}
	fmt.Fprintln(w)
	if r.Note != "" {
		fmt.Fprintln(w, "note: "+r.Note)
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	head := "group\tjobs\tVM hours\testimate USD\tGitHub-hosted USD\tsaving USD\t"
	if r.Billing {
		head += "billing " + orUSD(r.Currency) + "\t"
	}
	fmt.Fprintln(tw, head)
	line := func(x Row) {
		s := fmt.Sprintf("%s\t%d\t%.2f\t%.2f\t%.2f\t%.2f\t", x.Key, x.Jobs, x.VMHours, x.USD, x.GitHubUSD, x.SavingUSD)
		if r.Billing {
			if x.BillingUSD != nil {
				s += fmt.Sprintf("%.2f\t", *x.BillingUSD)
			} else {
				s += "-\t"
			}
		}
		fmt.Fprintln(tw, s)
	}
	for _, x := range r.Rows {
		line(x)
	}
	t := r.Total
	t.Key = "total"
	line(t)
	if err := tw.Flush(); err != nil {
		return err
	}
	if t.GitHubUSD > 0 {
		fmt.Fprintf(w, "saving: %.0f%% of the GitHub-hosted price (list prices; GitHub prices of %s)\n", 100*t.SavingUSD/t.GitHubUSD, GitHubPriceDate)
	}
	if r.NoEquivalent > 0 {
		fmt.Fprintf(w, "%d job(s) have no GitHub-hosted equivalent; their GitHub-hosted price is 0\n", r.NoEquivalent)
	}
	if r.UnusedVMs > 0 {
		fmt.Fprintf(w, "%d VM(s) ran no job (an idle runner, or the other VM of a hedge pair); the table has their VM cost, but they are not jobs\n", r.UnusedVMs)
	}
	return nil
}

func orUSD(c string) string {
	if c == "" {
		return "USD"
	}
	return c
}

// ParseSince reads a --since value: a Go duration (36h) or days (7d).
func ParseSince(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	if d, ok := strings.CutSuffix(s, "d"); ok {
		var n int
		if _, err := fmt.Sscanf(d, "%d", &n); err != nil || n <= 0 || fmt.Sprint(n) != d {
			return 0, fmt.Errorf("cost: --since %q: want a number of days (7d) or a duration (36h)", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("cost: --since %q: want a number of days (7d) or a duration (36h)", s)
	}
	return d, nil
}
