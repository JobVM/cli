// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
)

// startKnob is one setting of the part "Start here" of docs/knobs.md.
type startKnob struct {
	Name   string
	What   string // one sentence
	Note   string // after the default; "": none
	Change string // when to change it
}

// startHere are the settings that most installs decide, in the order of
// the decisions. The defaults come from the module (moduleKnobs).
var startHere = []startKnob{
	{"region", "The Google Cloud region of the controller and the runner VMs.",
		"",
		"Select it before the first apply, near your registries and data. For a move later, make a new install."},
	{"allowed_owners", "The GitHub organizations or users that can use the runners.",
		"Empty means all. The flag `--owner` sets it.",
		"Add a name when a second organization uses the install."},
	{"max_vms", "The most runner VMs at the same time; more jobs wait in the queue.",
		"This is no cap. `jobvm install` and `jobvm init` write `10` (flag `--max-vms`).",
		"Raise it when jobs wait and your [quotas](quotas.md) hold more VMs. Use a small number for a test install."},
	{"egress", "How the runner VMs connect to the internet.",
		"In a new network, each VM gets an external IP and accepts no inbound traffic (flag `--egress`).",
		"Use `self_nat` when a firewall must know your fixed IPs. See [the egress modes](egress.md)."},
	{"disk_default_gb", "The disk size of a job that has no `disk=` label.",
		"This means 75 GB.",
		"Use a smaller disk when the disk quota limits the parallel jobs. Use a larger one for large Docker images."},
	{"spend_limit_monthly_usd", "The estimated spend in USD at which new jobs stop for the rest of the month.",
		"This means no limit. `--production` writes `3000`.",
		"Set it for each install: a limit stops a runaway workflow. See [spend controls](spend-controls.md)."},
	{"allowed_public_repos", "The public repositories that can use the runners.",
		"Empty means none.",
		"Add `\"OWNER/REPO\"` for a public repository. Read [the risks](security.md#public-repositories-and-forks) first."},
	{"default_isolation", "How much a job can do on its own VM.",
		"With `standard`, a job can use sudo, Docker and the runner service account.",
		"Use `strict` when you do not trust the code of the jobs. A strict job has no sudo and no Docker."},
	{"overflow_regions", "More regions for jobs when the first region has no quota or no capacity.",
		"Empty means that jobs stay in `region`.",
		"Add one or two regions on the same continent when jobs fail to get a VM. See [multi-region](multi-region.md)."},
	{"alert_emails", "The e-mail addresses that get the alerts of the install.",
		"",
		"Set it for a production install, together with `alerts = {}`, which turns the alerts on."},
	{"name", "The name of the install, which starts the name of each resource.",
		"The flag `--name` sets it.",
		"Give a second install in the same project another name. Do not change it after the apply."},
	{"env", "The environment name that selects this install in a job label.",
		"Empty means `production` (flag `--env`).",
		"Give a second install another value, for example `test`. Its jobs then use `runs-on: jobvm/cpu=2/env=test`."},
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
	b.WriteString("others, and to change an install, edit `main.tf` and apply it.\n\n")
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
