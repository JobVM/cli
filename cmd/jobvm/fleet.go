// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"github.com/jobvm/cli/internal/texttable"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/internal/plural"
	"github.com/jobvm/cli/internal/textcut"
)

var fleetUsage = docsurl.Links(`usage: jobvm fleet --project P [--repo NAME] [--limit N] [--json]

  The use of max_vms now, the jobs that wait for a place, the VMs of the
  jobs, the warm pools, and the runs-on line of each fleet and preset: the
  same data as the Fleet page of the console. The data comes from the console
  of the controller (enable_console = true).
`)

var settingsUsage = docsurl.Links(`usage: jobvm settings --project P [--changed] [--json]

  The settings that the controller got from Terraform, with the Terraform
  names: the same data as the Settings page of the console. A secret, an
  address and an e-mail address are not shown. The data comes from the
  console of the controller (enable_console = true).
`)

func fleetCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	return featureCmd(ctx, "fleet", fleetUsage, consoleapi.FleetSpec, nil, args, out, printFleet)
}

func settingsCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	return featureCmd(ctx, "settings", settingsUsage, consoleapi.SettingsSpec, nil, args, out, printSettings)
}

func vmLimit(n int) string {
	if n == 0 {
		return "no limit"
	}
	return fmt.Sprint(n)
}

func waitText(n *int) string {
	if n == nil {
		return "not known"
	}
	return fmt.Sprint(*n)
}

func ageOf(at, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return at.Sub(t).Round(time.Minute).String()
}

func printFleet(out io.Writer, c common, r consoleapi.Fleet) {
	if r.Held != "" {
		fmt.Fprintf(out, "This install is %s: new jobs wait.\n", textcut.Printable(r.Held))
	}
	if r.QuotaFirst() {
		fmt.Fprintf(out, "%s %s See: jobvm quota plan\n", r.Quota.Text(), textcut.Printable(r.Quota.Why()))
	}
	if l := r.Install; l == nil {
		fmt.Fprintf(out, "Places in use of install %s: not known\n", c.name)
	} else {
		fmt.Fprintf(out, "Places in use of install %s: %d (max_vms: %s)\n", c.name, l.VMs, vmLimit(l.Max))
	}
	fmt.Fprintf(out, "Jobs that wait for a place: %s\n", waitText(r.Waiting))
	if w := r.Oldest; w != nil {
		fmt.Fprintf(out, "The longest wait: %s", ageOf(r.ReadAt, w.Since))
		if s := w.Text(); s != "" {
			fmt.Fprintf(out, " (%s)", textcut.Printable(s))
		}
		fmt.Fprintln(out)
	}
	if v := r.VCPUs; v != nil {
		fmt.Fprintf(out, "vCPUs: about %d (max_vcpus: %d)\n", v.Used, v.Max)
	}
	if r.Next != "" {
		fmt.Fprintf(out, "Next step: %s\n", textcut.Printable(r.Next))
	}
	table := func(title, head string, n int, row func(w io.Writer, i int)) {
		if n == 0 {
			return
		}
		fmt.Fprintf(out, "\n%s:\n", title)
		tw := texttable.New(out, 0)
		fmt.Fprintln(tw, head)
		for i := range n {
			row(tw, i)
		}
		tw.Flush()
	}
	table("Fleets", "FLEET\tVMS\tLIMIT\tWAITING", len(r.Fleets), func(w io.Writer, i int) {
		f := r.Fleets[i]
		wait := waitText(f.Waiting)
		if f.Max == 0 {
			wait = "-"
		}
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\n", dash(f.Name), f.VMs, vmLimit(f.Max), wait)
	})
	table("VMs of jobs", "VM\tSTATE\tAGE\tREPOSITORY\tJOB\tMACHINE\tZONE\tNOTE", len(r.VMs), func(w io.Writer, i int) {
		v := r.VMs[i]
		repo := dash(v.Repo)
		if v.Hidden {
			repo = "not shown"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s, %s\t%s\t%s\n", dash(v.Name), v.State, ageOf(r.ReadAt, v.Created), repo, dash(v.Job), dash(v.Type), v.Price, dash(v.Zone), dash(v.Note))
	})
	if r.Install != nil && r.VMsTotal == 0 {
		fmt.Fprintln(out, "\nNo VM of a job matches.")
	}
	if s := r.NextPart(); s != "" {
		fmt.Fprintln(out, s)
	}
	table("Warm pools", "POOL\tREADY\tIN PREPARATION\tSIZE NOW\tMODE\tLABEL", len(r.Pools), func(w io.Writer, i int) {
		p := r.Pools[i]
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%s, %s\t%s\n", dash(p.Name), p.Ready, p.Prepare, p.Want, p.Mode, p.Price, dash(p.Label))
	})
	fmt.Fprintln(out, "\nLabels for a workflow file:")
	for _, x := range r.Labels.Examples {
		fmt.Fprintf(out, "  runs-on: %s\n", textcut.Printable(x))
	}
	for _, x := range r.Labels.Own {
		fmt.Fprintf(out, "  runs-on: %s\n", textcut.Printable(x.RunsOn))
	}
	if n := len(r.Labels.Builtin); n > 0 {
		fmt.Fprintf(out, "  and %s: see --json\n", plural.N(n, "default preset", "default presets"))
	}
}

func printSettings(out io.Writer, c common, r consoleapi.Settings) {
	fmt.Fprintf(out, "Settings of install %s: %d, not the default: %d, not known: %d\n", c.name, r.Total, r.Changed, r.Unknown)
	for _, g := range r.Groups {
		fmt.Fprintf(out, "\n%s:\n", textcut.Printable(g.Name))
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, s := range g.Settings {
			note := ""
			if s.State == consoleapi.SettingChanged {
				note = "changed, default: " + s.Default
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", s.Name, dash(s.Value), textcut.Printable(note))
		}
		tw.Flush()
	}
	if len(r.Other) > 0 {
		fmt.Fprintf(out, "\nOther variables of the controller (values not shown): %s\n", textcut.Printable(strings.Join(r.Other, ", ")))
	}
	fmt.Fprintln(out, "\nTo change a setting, edit main.tf and run terraform apply.")
}
