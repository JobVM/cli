// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jobvm/cli/internal/labels"
)

// usage is the text of "jobvm help". It has each command one time, below the
// question that it answers. A line has at most 78 characters.
// TestUsageHasEachCommand checks both.
const usage = `jobvm: install, inspect and check a JobVM install

Usage: jobvm COMMAND [flags]. For the flags of one: jobvm COMMAND -h

Start:
  install    install on Google Cloud in one command; it asks before the apply
  doctor     check an install, and print the next step
  upgrade    show the steps to a new version, or change main.tf
  apply      plan and apply a change of main.tf; it asks before the apply
  uninstall  show what stays after terraform destroy (--dry-run)
  version    the version of the CLI (--project: of the install)

Each day:
  status     the runner VMs, the waiting jobs and the address of the console
  console    open the web console of the install in your browser
  logs       why a job waits or failed, and its log (--full: an archive)
  cost       the cost for each repository, workflow or day
  spend      the spend of today and of this month, and the limits
  events     the decisions of JobVM, counted by event and reason
  timeline   the time of each start phase of the jobs

Each day, with the console on (enable_console = true in main.tf):
  overview   the state of the install, the problems and the last 14 days
  jobs       the jobs that wait, run, failed or were slow (show, rerun)
  repos      jobs, failures, run time and cost of each repository
  alerts     the alert conditions that are true now
  report     the weekly report
  trends     start time, run time and failures of each day
  cost report  the cost of 7, 14 or 30 days, and why it changed
  fleet      the use of max_vms, the VMs, the warm pools and the labels
  capacity   where the cloud can give spot VMs now, with the price
  github     the GitHub Apps, the rate limits and the webhooks
  settings   the settings, and which are not the default
  audit      who changed something in the last 14 days
  optimize   findings that save money or time, with the change to make
  markers    change markers: measure from the time of a change
  mcp        the data of the console for an AI agent (MCP server on stdio)

Save money and time:
  rightsize  smaller or larger VM sizes, from the measured use
  cache      the hit rate and the problems of the caches (report)
  insights   a ranked report from the BigQuery insights views
  prices     the Google Cloud prices that the estimates use

Change and limits:
  control    pause, drain or continue all jobs (status, set-mode)
  quota      the cloud quotas that you need, and requests for more
  usage      the jobs of each month
  license    the state of the license (status, extend, install)
  migrate    change the runs-on labels of other runners to JobVM labels

Special:
  init       write the install files only
  telemetry  the vendor telemetry: what JobVM sends (show, history)
  attest     check the signed attestation of a job (verify)
  setup      plan GitLab runners (setup gitlab; preview)

Exit codes: 0 good, 1 a check failed or a read failed, 2 wrong input.

Console: the web pages of an install (jobs, cost, findings). "jobvm console"
opens them, and "jobvm status" prints the address. It is off until main.tf has
enable_console = true or console_iap_members.
`

// helpCommands has each command, with its subcommands. "jobvm help" knows
// only these words. TestHelpKnowsEachCommand compares it with dispatch.
var helpCommands = map[string][]string{
	"alerts":    nil,
	"report":    nil,
	"apply":     nil,
	"attest":    {"verify"},
	"audit":     nil,
	"cache":     {"report"},
	"capacity":  nil,
	"console":   nil,
	"control":   {"status", "set-mode"},
	"cost":      {"report"},
	"trends":    nil,
	"doctor":    nil,
	"events":    nil,
	"fleet":     nil,
	"github":    nil,
	"init":      nil,
	"insights":  nil,
	"install":   nil,
	"jobs":      {"show", "rerun"},
	"license":   {"status", "extend", "install"},
	"logs":      nil,
	"markers":   {"list", "show", "add", "remove", "ignore", "use"},
	"mcp":       nil,
	"settings":  nil,
	"migrate":   nil,
	"optimize":  {"list", "show", "accept", "dismiss", "fixed", "reopen", "pr"},
	"overview":  nil,
	"prices":    nil,
	"quota":     {"plan", "request", "status"},
	"repos":     {"show"},
	"rightsize": nil,
	"setup":     {"gitlab"},
	"spend":     {"status", "resume"},
	"status":    nil,
	"telemetry": {"show", "history"},
	"timeline":  nil,
	"uninstall": nil,
	"upgrade":   nil,
	"usage":     nil,
	"version":   nil,
}

// unknownCommand is the error for a word that is no command, with the nearest
// one.
func unknownCommand(word string) error {
	if best := labels.Nearest(word, slices.Sorted(maps.Keys(helpCommands))); best != "" {
		return fmt.Errorf("unknown command %q; did you mean %q? For the list, run: jobvm help", word, best)
	}
	return fmt.Errorf("unknown command %q. For the list, run: jobvm help", word)
}

// helpArgs gives the command line that prints the help for the words after
// "jobvm help". nil: the list of all commands.
//
// The help must never start an action. Thus the result is one of a fixed
// set of lines: COMMAND -h, or COMMAND SUBCOMMAND -h, with words of
// helpCommands only. "-h" is always the first argument of the flag parse,
// so it cannot be the value of a flag, and no positional argument can stop
// the parse before it. Each other line is an error.
func helpArgs(words []string) ([]string, error) {
	if len(words) == 0 || len(words) == 1 && slices.Contains([]string{"help", "-h", "-help", "--help"}, words[0]) {
		return nil, nil
	}
	cmd := words[0]
	subs, ok := helpCommands[cmd]
	if !ok {
		return nil, fmt.Errorf("help: %w", unknownCommand(cmd))
	}
	if len(words) == 1 {
		return []string{cmd, "-h"}, nil
	}
	if len(subs) == 0 {
		return nil, fmt.Errorf("help: unexpected argument %q. Run: jobvm help %s", words[1], cmd)
	}
	if !slices.Contains(subs, words[1]) {
		return nil, fmt.Errorf("help: %s has no subcommand %q (%s)", cmd, words[1], strings.Join(subs, ", "))
	}
	if len(words) > 2 {
		return nil, fmt.Errorf("help: unexpected argument %q. Run: jobvm help %s %s", words[2], cmd, words[1])
	}
	if cmd == "optimize" {
		// Its subcommands have one flag list, and each needs an ID before
		// the flags.
		return []string{cmd, "-h"}, nil
	}
	return []string{cmd, words[1], "-h"}, nil
}
