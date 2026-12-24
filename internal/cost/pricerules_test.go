// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cost

import (
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// TestGitHubPriceEachSize: each GitHub-hosted size has its own price, and
// one vCPU more takes the next size. The savings of a report use it.
func TestGitHubPriceEachSize(t *testing.T) {
	type size struct {
		cpu int
		usd float64
	}
	for arch, sizes := range map[string][]size{
		"x64":   {{1, 0.002}, {2, 0.006}, {4, 0.012}, {8, 0.022}, {16, 0.042}, {32, 0.082}, {64, 0.162}, {96, 0.252}},
		"arm64": {{2, 0.005}, {4, 0.008}, {8, 0.014}, {16, 0.026}, {32, 0.050}, {64, 0.098}},
	} {
		for i, s := range sizes {
			if usd, ok := GitHubPerMinute(arch, s.cpu, false); !ok || usd != s.usd {
				t.Errorf("%s, %d vCPUs: %v %v; want %v", arch, s.cpu, usd, ok, s.usd)
			}
			usd, ok := GitHubPerMinute(arch, s.cpu+1, false)
			if last := i == len(sizes)-1; ok == last || (!last && usd != sizes[i+1].usd) {
				t.Errorf("%s, %d vCPUs: %v %v; want the next size", arch, s.cpu+1, usd, ok)
			}
		}
	}
	for _, c := range []struct {
		arch string
		cpu  int
		usd  float64
		ok   bool
	}{{"x64", 4, 0.052, true}, {"x64", 5, 0, false}, {"arm64", 2, 0, false}} {
		if usd, ok := GitHubPerMinute(c.arch, c.cpu, true); usd != c.usd || ok != c.ok {
			t.Errorf("GPU, %s, %d vCPUs: %v %v; want %v %v", c.arch, c.cpu, usd, ok, c.usd, c.ok)
		}
	}
}

// TestReportSums: a report counts the records from the start of the
// period, adds all billing rows of one key, and gives the savings of each
// row.
func TestReportSums(t *testing.T) {
	since := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
	rec := func(at time.Time, repo string, usd, github float64) provider.CostRecord {
		return provider.CostRecord{Time: at, Job: "1", Repo: repo, Seconds: 3600, USD: usd, GitHubUSD: github}
	}
	recs := []provider.CostRecord{
		rec(since.Add(-time.Second), "Acme/web.app", 100, 100), // before the period
		rec(since, "Acme/web.app", 1, 5),
		rec(since.Add(time.Hour), "Acme/api_2-x9", 3, 4),
	}
	// The billing export has the names in the label form.
	billing := []provider.BillingRow{
		{Day: "2026-11-14", Repo: "acme/web_app", USD: 2, Currency: "EUR"},
		{Day: "2026-11-15", Repo: "acme/web_app", USD: 0.5},
		{Day: "2026-11-15", Repo: "acme/api_2-x9", USD: 4, Currency: "EUR"},
	}
	rep, err := Build(recs, billing, "", "", since, since.AddDate(0, 0, 7))
	if err != nil {
		t.Fatal(err)
	}
	if rep.By != ByRepo || rep.Currency != "EUR" || len(rep.Rows) != 2 {
		t.Fatalf("by %q, currency %q, rows %+v; want repo, EUR, 2 rows", rep.By, rep.Currency, rep.Rows)
	}
	for i, w := range []struct {
		key                  string
		usd, saving, billing float64
	}{{"acme/api_2-x9", 3, 1, 4}, {"acme/web_app", 1, 4, 2.5}} { // the most cost first
		r := rep.Rows[i]
		if r.Key != w.key || r.Jobs != 1 || !near(r.USD, w.usd) || !near(r.SavingUSD, w.saving) || r.BillingUSD == nil || !near(*r.BillingUSD, w.billing) {
			t.Errorf("row %d: %+v; want %+v", i, r, w)
		}
	}
	one, err := Build(recs, billing, ByDay, "acme/web.app", since, since.AddDate(0, 0, 7))
	if err != nil {
		t.Fatal(err)
	}
	if one.Total.Jobs != 1 || !near(one.Total.SavingUSD, 4) || one.Total.BillingUSD == nil || !near(*one.Total.BillingUSD, 2.5) ||
		len(one.Rows) != 2 || one.Rows[0].Key != "2026-11-14" || one.Rows[1].Key != "2026-11-15" {
		t.Errorf("one repository by day: total %+v, rows %+v", one.Total, one.Rows)
	}
}
