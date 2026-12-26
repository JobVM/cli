// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jobvm/cli/internal/spend"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// spendTarget finds the state store, the environment and the spend
// settings of the install. Tests replace it.
var spendTarget = func(ctx context.Context, c common) (provider.StateStore, string, gcpdoctor.SpendSettings, error) {
	if c.provider != "gcp" {
		return nil, "", gcpdoctor.SpendSettings{}, fmt.Errorf("spend supports only the gcp provider now")
	}
	api, err := gcpdoctor.NewHTTPAPI(ctx, c.project)
	if err != nil {
		return nil, "", gcpdoctor.SpendSettings{}, err
	}
	return gcpdoctor.SpendTarget(ctx, api, provider.DoctorOptions{Name: c.name, Project: c.project, Region: c.region})
}

const spendUsage = `usage: jobvm spend status|resume --project P [--region R] [--name jobvm]

  status   the estimated spend of today and this month (UTC), the limits,
           the caps and the budget stop
  resume   end an active budget stop; the budget does not stop new jobs
           again in this budget month (writes the state object)
`

// spendCmd is "jobvm spend": status and resume of the spend controls
// (docs/spend-controls.md). "resume" writes one state object.
func spendCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		fmt.Fprint(out, spendUsage)
		if len(args) > 0 && slices.Contains([]string{"-h", "-help", "--help"}, args[0]) {
			return 0, nil
		}
		return 2, nil
	}
	sub := args[0]
	fs := flag.NewFlagSet("spend "+sub, flag.ContinueOnError)
	var c common
	c.bindInstall(fs)
	asJSON := fs.Bool("json", false, "status: print JSON")
	by := fs.String("by", "", "resume: the operator name in the state (default: $USER)")
	if err := parseFlags(fs, args[1:], out, spendUsage); err != nil {
		return 2, err
	}
	if sub != "status" && sub != "resume" {
		fmt.Fprint(out, spendUsage)
		return 2, fmt.Errorf("unknown spend command %q", sub)
	}
	if c.provider == "gcp" {
		if err := c.check(); err != nil {
			return 2, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	st, env, set, err := spendTarget(ctx, c)
	if err != nil {
		return 1, err
	}
	l := &spend.Ledger{Store: st, Env: env, TTL: -1, Parallel: 40} // all keys of a month: a person waits
	now := time.Now()
	if sub == "resume" {
		who := *by
		if who == "" {
			who = firstEnv("USER", "LOGNAME")
		}
		s, err := l.Resume(ctx, who, now)
		if errors.Is(err, spend.ErrNotStopped) {
			fmt.Fprintln(out, "The budget stop is not active. Nothing to do.")
			return 0, nil
		}
		if err != nil {
			return 1, err
		}
		fmt.Fprintf(out, "The budget stop is off. New jobs get VMs within about %s.\n", spend.DefaultCacheTTL)
		fmt.Fprintf(out, "The budget does not stop new jobs again before %s.\n", s.ResumedUntil.UTC().Format(time.RFC3339))
		fmt.Fprintln(out, "The spend limits stay. To allow more spend, change spend_limit_* in Terraform.")
		return 0, nil
	}
	var stop spend.Stop
	var stopErr error
	var wg sync.WaitGroup
	wg.Go(func() { stop, stopErr = l.GetStop(ctx, now) })
	tot, err := l.Totals(ctx, now)
	wg.Wait()
	if err := cmp.Or(err, stopErr); err != nil {
		return 1, err
	}
	s := spend.BuildStatus(set.Limits, tot, stop, set.MaxVMs, set.MaxVCPUs, now)
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return 0, enc.Encode(s)
	}
	writeSpendStatus(out, c, s, set.PushSA != "")
	return 0, nil
}

func limitText(v float64) string {
	if v <= 0 {
		return "none"
	}
	return fmt.Sprintf("%.2f USD", v)
}

func writeSpendStatus(out io.Writer, c common, s spend.Status, budget bool) {
	fmt.Fprintf(out, "jobvm spend: %s\n", s.State)
	fmt.Fprintf(out, "today %s (UTC): %.2f USD, limit %s\n", s.Totals.Date, s.Totals.DayUSD, limitText(s.Limits.DailyUSD))
	fmt.Fprintf(out, "month %s: %.2f USD, limit %s\n", s.Totals.Month, s.Totals.MonUSD, limitText(s.Limits.MonthlyUSD))
	owners := make([]string, 0, len(s.Totals.Owners)+len(s.Limits.Owners))
	for o := range s.Totals.Owners {
		owners = append(owners, o)
	}
	for o := range s.Limits.Owners {
		if _, ok := s.Totals.Owners[o]; !ok {
			owners = append(owners, o)
		}
	}
	slices.Sort(owners)
	for _, o := range owners {
		fmt.Fprintf(out, "  owner %s: %.2f USD, limit %s\n", o, s.Totals.Owners[o], limitText(s.Limits.Owners[o]))
	}
	caps := func(n int) string {
		if n <= 0 {
			return "no limit"
		}
		return fmt.Sprint(n)
	}
	fmt.Fprintf(out, "caps: max_vms %s, max_vcpus %s\n", caps(s.Caps.MaxVMs), caps(s.Caps.MaxVCPUs))
	switch {
	case s.Stop.Active(s.Now):
		fmt.Fprintf(out, "budget stop: ACTIVE since %s until %s\n", s.Stop.Since.Format(time.RFC3339), s.Stop.Until.UTC().Format(time.RFC3339))
		fmt.Fprintln(out, c.cmd("  run \"jobvm spend resume\" to allow new jobs"))
	case budget:
		fmt.Fprintf(out, "budget stop: on at %.0f%%, not active\n", 100*s.Limits.StopRatio)
	default:
		fmt.Fprintln(out, "budget stop: off (Terraform budget_amount = 0)")
	}
	if !s.Stop.LastNotice.IsZero() {
		fmt.Fprintf(out, "  last budget notice %s: %.2f of %.2f %s\n", s.Stop.LastNotice.Format(time.RFC3339),
			s.Stop.CostAmount, s.Stop.BudgetAmount, s.Stop.Currency)
	}
	if !s.Stop.ResumedAt.IsZero() {
		fmt.Fprintf(out, "  resumed %s by %s; no budget stop before %s\n", s.Stop.ResumedAt.Format(time.RFC3339),
			s.Stop.ResumedBy, s.Stop.ResumedUntil.UTC().Format(time.RFC3339))
	}
	for _, r := range s.Reasons {
		fmt.Fprintln(out, c.cmd("- "+r))
	}
	fmt.Fprintln(out, "The estimate counts VMs that ended (list price x VM life). Running VMs count when they end.")
}
