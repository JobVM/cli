// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"

	"github.com/jobvm/cli/internal/labels"
)

// startKnob is one setting of the part "Start here" of docs/knobs.md.
type startKnob struct {
	Name   string
	What   string // one sentence
	Note   string // after the default; "": none
	Change string // when to change it
}

// startHere are the settings that most installs decide, in the order of
// the decisions. A setting is here when an install or its setup decides
// it: a flag of jobvm install, a line of --production, or a next step in
// docs/troubleshooting.md. The defaults come from the module
// (moduleKnobs). Take other values from the code too, not by hand.
var startHere = []startKnob{
	{"region", "The Google Cloud region of the controller and the runner VMs.",
		"The flag `--region` sets it.",
		"Select it before the first apply, near your registries and data. For a move later, make a new install. See [regions](golden-setup.md#4-regions-and-overflow-regions)."},
	{"allowed_owners", "The GitHub organizations or users that can use the runners.",
		"Empty means all. The flag `--owner` sets it.",
		"Add a name when a second organization uses the install. See [the refused owner](troubleshooting.md#the-owner-is-not-in-the-list)."},
	{"allowed_public_repos", "The public repositories that can use the runners.",
		"Empty means none.",
		"Add `\"OWNER/REPO\"` for a public repository. Read [the risks](security.md#public-repositories-and-forks) first."},
	{"max_vms", "The most runner VMs at the same time; more jobs wait in the queue.",
		fmt.Sprintf("This is no cap. `jobvm init` writes `%d`, and `jobvm install` writes what your quotas hold, at most that number (flag `--max-vms`).", defaultMaxVMs),
		"Raise it when jobs wait and your [quotas](quotas.md) hold more VMs. Use a small number for a test install."},
	{"spend_limit_daily_usd", "The estimated spend in USD at which new jobs stop for the rest of the UTC day.",
		"This means no limit. `--production` writes `" + productionValue("spend_limit_daily_usd") + "`.",
		"Set it for each install, to about 2 times the cost of a normal day. It stops a runaway workflow. See [spend controls](spend-controls.md)."},
	{"spend_limit_monthly_usd", "The estimated spend in USD at which new jobs stop for the rest of the UTC month.",
		"This means no limit. `--production` writes `" + productionValue("spend_limit_monthly_usd") + "`.",
		"Set it to about 1.2 times the cost of a normal month. It must not be less than the daily limit. See [spend controls](spend-controls.md#settings)."},
	{"egress", "How the runner VMs connect to the internet.",
		"In a new network, each VM gets an external IP and accepts no inbound traffic (flag `--egress`).",
		"Use `self_nat` when a firewall must know your fixed IPs. See [the egress modes](egress.md)."},
	{"disk_default_gb", "The disk size of a job that has no `disk=` label.",
		fmt.Sprintf("This means %d GB.", labels.Defaults().DiskGB),
		"Use a smaller disk when the [disk quota](quotas.md#first-run-in-a-new-project) limits the parallel jobs. Use a larger one for large Docker images."},
	{"alerts", "The alert policies of the install, for example for failed VM starts.",
		"This means no alerts. `--production` writes `" + productionValue("alerts") + "`.",
		"Set `{}` for a production install. It turns on all policies with their default values. See [alerts](observability.md#slos-and-alerts)."},
	{"alert_emails", "The e-mail addresses that get the alerts of the install.",
		"Empty means that no e-mail goes out.",
		"Set it together with `alerts`. See [the alert channels](observability.md#alert-policies-terraform)."},
	{"name", "The name of the install, which starts the name of each resource.",
		"The flag `--name` sets it.",
		"Give a second install in the same project another name. Do not change it after the apply. See [a second install](cli.md#the-first-settings-and-a-second-install)."},
	{"env", "The environment name that selects this install in a job label.",
		"Empty means `production` (flag `--env`).",
		"Give a second install another value, for example `test`. Its jobs then use `runs-on: jobvm/cpu=2/env=test`. See [a second install](cli.md#the-first-settings-and-a-second-install)."},
}

// renderStartHere writes the part "Start here". It has no table: a phone
// shows headings and short lists better than a wide table.
func renderStartHere(knobs []Knob) string {
	def := map[string]string{}
	for _, k := range knobs {
		def[k.Name] = "`" + k.Default + "`"
		if k.Required() {
			def[k.Name] = "required"
		}
	}
	var b strings.Builder
	b.WriteString("## Start here\n\n")
	fmt.Fprintf(&b, "Most installs decide only these %d settings. The other variables have\n", len(startHere))
	b.WriteString("defaults that work. All of them are in [the reference](#all-variables).\n\n")
	b.WriteString("For a new install, `jobvm install` has a flag for some of them\n")
	b.WriteString("([the flags](cli.md#the-first-settings-and-a-second-install)). For the\n")
	b.WriteString("others, and to change an install, edit `main.tf` and run\n[`jobvm apply`](cli.md#jobvm-apply). To turn on the web page of the install,\nsee [the admin console](../README.md#the-admin-console).\n\n")
	item := func(s string) {
		b.WriteString("- " + wrapComment(s, 72, "  ") + "\n")
	}
	for _, s := range startHere {
		fmt.Fprintf(&b, "### `%s`\n\n%s\n\n", s.Name, wrapComment(s.What, 74, ""))
		d := "Default: " + def[s.Name] + "."
		if s.Note != "" {
			d += " " + s.Note
		}
		item(d)
		item("Change it: " + strings.ToLower(s.Change[:1]) + s.Change[1:])
		b.WriteString("\n")
	}
	return b.String()
}
