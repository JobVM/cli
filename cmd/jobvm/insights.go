// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jobvm/cli/internal/cost"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/insights"
	"github.com/jobvm/cli/internal/optimizewire"
	"github.com/jobvm/cli/internal/textcut"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

var insightsUsage = docsurl.Links(`usage: jobvm insights --project P [--name jobvm] [--dataset P.D] [--since 14d] [--repo owner/name] [--kind K] [--limit 10] [--max 10000] [--json]
       jobvm insights --source findings --project P [--name jobvm] [--since 17d] [--repo owner/name] [--rule R] [--limit 10] [--console-url URL] [--json]

  Short ranked report from the JobVM insights data (docs/cli.md#jobvm-insights).
  All calls are read-only. JobVM changes no workflow and no setting.

  --source views (default): reads the BigQuery views daily_rollup and
  regressions in PROJECT.<name>_insights (or --dataset /
  JOBVM_INSIGHTS_DATASET) with your Google credentials. Requires
  roles/bigquery.jobUser on --project and roles/bigquery.dataViewer on
  the insights dataset and its linked log dataset (plus the billing
  export dataset when real cost is joined). Each run bills the bytes
  scanned by the two queries.

  --source findings: calls GET /console/api/insights/findings on the
  controller (opt-in Terraform insights_findings = true with insights =
  true and enable_console = true; docs/optimize.md). On GCP, the CLI
  reads the console URL from Cloud Run and the token from Secret Manager
  (NAME-console-token), or uses --console-url / JOBVM_CONSOLE_URL and
  JOBVM_CONSOLE_TOKEN.
`)

// newInsightsBQ creates the BigQuery client for jobvm insights. Tests replace it.
var newInsightsBQ = func(ctx context.Context, project string) (insights.BigQuery, error) {
	return gcpdoctor.NewBigQueryClient(ctx, project)
}

// insightsNow returns the current UTC time. Tests replace it.
var insightsNow = time.Now

// insightsFindingsReport is the JSON output of jobvm insights --source findings.
type insightsFindingsReport struct {
	Install string `json:"install"`
	optimizewire.FactsReport
}

// insightsCmd is "jobvm insights".
func insightsCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("insights", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { fmt.Fprint(out, insightsUsage); fs.PrintDefaults() }
	var c common
	c.bind(fs)
	source := fs.String("source", insights.SourceViews, "data source: views (BigQuery daily_rollup and regressions) or findings (console API)")
	dataset := fs.String("dataset", "", "BigQuery dataset PROJECT.DATASET for --source views (default: JOBVM_INSIGHTS_DATASET or PROJECT.<name>_insights)")
	since := fs.String("since", "", "period: days (14d) or a duration (36h); default 14d for views, 17d for findings")
	kind := fs.String("kind", "", "only this kind for --source views: "+strings.Join(insights.KnownKinds(), ", "))
	rule := fs.String("rule", "", "only this rule for --source findings, for example rightsize or step_regression")
	limit := fs.Int("limit", insights.DefaultLimit, fmt.Sprintf("maximum items to print (1 to %d)", insights.MaxLimit))
	maxRows := fs.Int("max", insights.DefaultMaxRows, fmt.Sprintf("maximum rows to read per BigQuery view query (1 to %d)", insights.MaxRowsLimit))
	consoleURL := fs.String("console-url", "", "controller URL for --source findings (default: JOBVM_CONSOLE_URL, or the Cloud Run service URL)")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if fs.NArg() > 0 {
		return 2, fmt.Errorf("insights: unexpected argument %q", fs.Arg(0))
	}
	if len(c.repos) > 1 {
		return 2, errors.New("--repo: give one repository")
	}
	repo := ""
	if len(c.repos) == 1 {
		repo = c.repos[0]
	}
	if *limit < 1 || *limit > insights.MaxLimit {
		return 2, fmt.Errorf("--limit must be from 1 to %d", insights.MaxLimit)
	}
	if *maxRows < 1 || *maxRows > insights.MaxRowsLimit {
		return 2, fmt.Errorf("--max must be from 1 to %d", insights.MaxRowsLimit)
	}

	switch *source {
	case insights.SourceViews:
		if *rule != "" {
			return 2, errors.New("--rule applies only to --source findings (use --kind for views)")
		}
		if *consoleURL != "" {
			return 2, errors.New("--console-url applies only to --source findings")
		}
		if *kind != "" && !insights.KnownKind(*kind) {
			return 2, fmt.Errorf("--kind %q: want one of %s", *kind, strings.Join(insights.KnownKinds(), ", "))
		}
		rawSince := *since
		if rawSince == "" {
			rawSince = fmt.Sprintf("%dd", insights.DefaultSinceDays)
		}
		d, err := cost.ParseSince(rawSince)
		if err != nil {
			return 2, err
		}
		if d > insights.MaxSinceDays*24*time.Hour {
			return 2, fmt.Errorf("--since must be at most %dd", insights.MaxSinceDays)
		}
		if c.provider != "gcp" {
			return 2, fmt.Errorf("insights --source views supports only the gcp provider (got %q)", c.provider)
		}
		if err := c.check(); err != nil {
			return 2, err
		}
		ds := firstNonEmpty(*dataset, firstEnv("JOBVM_INSIGHTS_DATASET"), insights.DefaultDataset(c.project, c.name))
		if !insights.ValidDataset(ds) {
			return 2, fmt.Errorf("--dataset %q: want PROJECT.DATASET", ds)
		}
		return runInsightsViews(ctx, c, ds, d, repo, *kind, *limit, *maxRows, *asJSON, out)

	case insights.SourceFindings:
		if *dataset != "" {
			return 2, errors.New("--dataset applies only to --source views")
		}
		if *kind != "" {
			return 2, errors.New("--kind applies only to --source views (use --rule for findings)")
		}
		rawSince := *since
		if rawSince == "" {
			rawSince = fmt.Sprintf("%dd", optimizewire.DefaultFactsDays)
		}
		d, err := cost.ParseSince(rawSince)
		if err != nil {
			return 2, err
		}
		days := int(math.Ceil(d.Hours() / 24))
		if days < 1 || days > optimizewire.MaxFactsDays {
			return 2, fmt.Errorf("--since for --source findings must be from 1d to %dd", optimizewire.MaxFactsDays)
		}
		needsGCP := c.provider == "gcp" && (firstNonEmpty(*consoleURL, firstEnv("JOBVM_CONSOLE_URL")) == "" || firstEnv("JOBVM_CONSOLE_TOKEN") == "")
		if needsGCP {
			if err := c.check(); err != nil {
				return 2, err
			}
		}
		return runInsightsFindings(ctx, c, *consoleURL, days, *limit, *rule, repo, *asJSON, out)

	default:
		return 2, fmt.Errorf("--source %q: want %s or %s", *source, insights.SourceViews, insights.SourceFindings)
	}
}

func runInsightsViews(ctx context.Context, c common, ds string, d time.Duration, repo, kind string, limit, maxRows int, asJSON bool, out io.Writer) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	bq, err := newInsightsBQ(ctx, c.project)
	if err != nil {
		return 2, err
	}
	until := insightsNow().UTC().Truncate(time.Second)
	since := until.Add(-d)
	rep, err := insights.Read(ctx, bq, insights.Options{
		Project: c.project,
		Install: c.name,
		Dataset: ds,
		Repo:    repo,
		Kind:    kind,
		Since:   since,
		Until:   until,
		Limit:   limit,
		MaxRows: maxRows,
	})
	if err != nil {
		switch {
		case gcpdoctor.IsNotFound(err):
			return 1, fmt.Errorf("%w (check --dataset %s, or set insights = true in Terraform and apply)", err, ds)
		case gcpdoctor.IsDenied(err):
			return 1, fmt.Errorf("%w (grant roles/bigquery.jobUser on %s and roles/bigquery.dataViewer on %s and its linked log dataset)", err, c.project, ds)
		}
		return 1, err
	}
	for i := range rep.Items {
		rep.Items[i].Action = c.cmd(rep.Items[i].Action)
	}
	if asJSON {
		return 0, insights.WriteJSON(out, rep)
	}
	insights.WriteText(out, rep)
	return 0, nil
}

func runInsightsFindings(ctx context.Context, c common, consoleURL string, days, limit int, rule, repo string, asJSON bool, out io.Writer) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	a, err := optimizeTarget(ctx, c, consoleURL)
	if err != nil {
		return 1, err
	}
	rep, err := a.GetInsightsFindings(ctx, days, limit, rule, repo)
	if err != nil {
		return 1, err
	}
	if asJSON {
		return 0, writeIndented(out, insightsFindingsReport{Install: c.name, FactsReport: rep})
	}
	printInsightsFindings(out, c.name, rep, rule, repo)
	return 0, nil
}

func printInsightsFindings(out io.Writer, install string, rep optimizewire.FactsReport, rule, repo string) {
	fmt.Fprintf(out, "Insights findings: install %s (source %s)\n", textcut.Printable(install), textcut.Printable(rep.Source))
	fmt.Fprintf(out, "Window: %s to %s UTC\n", rep.Since.UTC().Format("2006-01-02"), rep.Until.UTC().Format("2006-01-02"))
	if repo != "" || rule != "" {
		var fs []string
		if repo != "" {
			fs = append(fs, "repo="+textcut.Printable(repo))
		}
		if rule != "" {
			fs = append(fs, "rule="+textcut.Printable(rule))
		}
		fmt.Fprintf(out, "Filters: %s\n", strings.Join(fs, ", "))
	}
	fmt.Fprintf(out, "Scanned: %d jobs, %d steps, %s billed\n", rep.Jobs, rep.Steps, insights.FormatBytes(rep.BytesBilled))
	if rep.Truncated {
		fmt.Fprintln(out, "Note: a BigQuery read reached its row limit on the controller. Use a shorter --since.")
	}
	if len(rep.Findings) == 0 {
		fmt.Fprintln(out)
		fmt.Fprintln(out, "No findings in this window.")
		return
	}
	fmt.Fprintln(out)
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "RANK\tID\tRULE/KIND\tSCOPE\tUSD/30D\tMIN/30D\tBASIS\tCONFIDENCE\tCHANGE")
	for i, f := range rep.Findings {
		fmt.Fprintf(tw, "%d\t%s\t%s/%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			i+1, f.ID, textcut.Printable(f.Rule), textcut.Printable(f.Kind),
			textcut.Printable(f.Scope.String()), usd30(f.Saving), min30(f.Saving),
			basisCell(f.Saving), f.Confidence, textcut.Printable(changeText(f.Change)))
	}
	tw.Flush()
	fmt.Fprintln(out)
	fmt.Fprintf(out, "Showing %d findings. Use --json for full evidence and details.\n", len(rep.Findings))
}
