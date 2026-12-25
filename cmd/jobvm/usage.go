// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/progress"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	jobusage "github.com/jobvm/cli/internal/usage"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
	hldoctor "github.com/jobvm/cli/providers/homelab/doctor"
)

// usageTarget finds the state store, the environment and the job limit of
// the install. Tests replace it.
var usageTarget = func(ctx context.Context, c common, envFile string) (provider.StateStore, string, int64, error) {
	switch c.provider {
	case "gcp":
		api, err := gcpdoctor.NewHTTPAPI(ctx, c.project)
		if err != nil {
			return nil, "", 0, err
		}
		return gcpdoctor.UsageTarget(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
	case "homelab":
		return hldoctor.UsageTarget(envFile)
	}
	return nil, "", 0, fmt.Errorf("usage supports the gcp and homelab providers")
}

var usageUsage = docsurl.Links(`usage: jobvm usage --project P [--region R] [--name jobvm] [--months 13] [--json]
       jobvm usage --provider homelab [--env-file /etc/jobvm/jobvm.env] [--months 13] [--json]

  The jobs that started on a runner in each UTC month (job usage metering), the
  soft job limit and the license tier. It only reads the state of the
  controller. See docs/usage-metering.md.
`)

// usageCmd is "jobvm usage": the monthly job counts. It reads the same
// state objects as the doctor check gcp.job-usage (hl.job-usage).
func usageCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("usage", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.Usage = func() { printHelp(out, fs, usageUsage) }
	var c common
	c.bindInstall(fs)
	asJSON := fs.Bool("json", false, "print JSON")
	months := fs.Int("months", 13, "the number of months, the current month included")
	envFile := fs.String("env-file", "", "homelab: the env file (default /etc/jobvm/jobvm.env)")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if *months < 1 || *months > 120 {
		return 2, fmt.Errorf("--months: want 1 to 120, got %d", *months)
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	st, env, limit, err := usageTarget(ctx, c, *envFile)
	if err != nil {
		return 1, err
	}
	ctx, _ = progress.Begin(ctx, "reads the job counts", 0)
	r, err := jobusage.BuildReport(ctx, st, env, limit, *months, time.Now())
	if err != nil {
		return 1, err
	}
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(r)
	}
	writeUsage(out, r)
	return 0, nil
}

func writeUsage(out io.Writer, r jobusage.Report) {
	fmt.Fprintf(out, "jobvm usage: %s\n", r.Summary())
	switch r.Level {
	case jobusage.LevelOver:
		fmt.Fprintln(out, "The limit is reached. Jobs still run: the limit only warns.")
	case jobusage.LevelWarning:
		fmt.Fprintln(out, "80% of the limit is reached. Jobs still run: the limit only warns.")
	}
	if t := r.NotFoundText(); t != "" {
		fmt.Fprintf(out, "%s. Run the command again.\n", t)
	}
	fmt.Fprintln(out)
	tw := texttable.New(out, tabwriter.AlignRight)
	fmt.Fprintln(tw, "MONTH\tJOBS\tVM\tPOOL\tSERVERLESS\tWORKER\t")
	for _, m := range r.Months {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t\n", m.Month, m.Jobs,
			m.Kinds[jobusage.KindVM], m.Kinds[jobusage.KindPool], m.Kinds[jobusage.KindServerless], m.Kinds[jobusage.KindWorker])
	}
	tw.Flush()
	fmt.Fprintln(out)
	fmt.Fprintf(out, "peak month %s: %d jobs; tier: %s\n", r.Peak.Month, r.Peak.Jobs, r.Tier.Name)
	if i := slices.IndexFunc(jobusage.Tiers, func(t jobusage.Tier) bool { return t == r.Tier }); i >= 0 && i+1 < len(jobusage.Tiers) {
		next := jobusage.Tiers[i+1]
		fmt.Fprintf(out, "next tier: %s\n", next.Name)
	}
	names := make([]string, len(jobusage.Tiers))
	for i, t := range jobusage.Tiers {
		names[i] = t.Name
	}
	fmt.Fprintf(out, "tiers: %s\n", strings.Join(names, "; "))
}
