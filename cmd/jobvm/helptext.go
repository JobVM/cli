// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The help of one command: its text, its own flags, then the flags that most
// commands have. No line is longer than a terminal of 80 columns.

import (
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"
)

const helpWidth = 78

// commonFlags come last in the help: they are the same in most commands.
var commonFlags = []string{"project", "region", "name", "provider", "json", "console-url"}

const exitCodes = "Exit codes: 0 good, 1 a problem was found or a read failed, 2 wrong input."

// printHelp prints the help text of a command and its flags.
func printHelp(out io.Writer, fs *flag.FlagSet, text string) {
	text = strings.TrimRight(text, "\n")
	text = strings.TrimSpace(strings.TrimSuffix(text, "Flags:"))
	for _, l := range strings.Split(text, "\n") {
		fmt.Fprintln(out, wrapLine(l, helpIndent(l)))
	}
	var own, common []*flag.Flag
	fs.VisitAll(func(f *flag.Flag) {
		if slices.Contains(commonFlags, f.Name) {
			common = append(common, f)
		} else {
			own = append(own, f)
		}
	})
	if len(own) == 0 {
		own, common = common, nil
	}
	if len(own) > 0 {
		fmt.Fprintln(out, "\nFlags:")
	}
	for _, f := range own {
		printFlag(out, f)
	}
	if len(common) > 0 {
		fmt.Fprintln(out, "\nFlags that most commands have:")
	}
	for _, f := range common {
		printFlag(out, f)
	}
	if !strings.Contains(strings.ToLower(text), "exit code") {
		fmt.Fprintf(out, "\n%s\n", exitCodes)
	}
}

func printFlag(out io.Writer, f *flag.Flag) {
	name, usage := flag.UnquoteUsage(f)
	head := "  --" + f.Name
	if name != "" {
		head += " " + strings.ToUpper(name)
	}
	fmt.Fprintln(out, head)
	if d := f.DefValue; d != "" && d != "0" && d != "false" && d != "0s" && !strings.Contains(usage, "(default") {
		usage += " (default " + d + ")"
	}
	for _, l := range strings.Split(usage, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			fmt.Fprintln(out, wrapLine("      "+l, "      "))
		}
	}
}

// helpIndent is the indent of the lines that wrapLine adds.
func helpIndent(l string) string {
	indent := l[:len(l)-len(strings.TrimLeft(l, " "))]
	if strings.Contains(l, "jobvm ") && (strings.HasPrefix(l, "usage:") || strings.HasPrefix(strings.TrimSpace(l), "jobvm ")) {
		return indent + "           "
	}
	return indent
}

// wrapLine breaks a line at a space when it is longer than helpWidth. A word
// that is longer, for example an address, stays in one piece.
func wrapLine(l, indent string) string {
	var out []string
	for len(l) > helpWidth {
		start := len(l) - len(strings.TrimLeft(l, " "))
		i := strings.LastIndex(l[start:min(helpWidth+1, len(l))], " ")
		if i <= 0 {
			if i = strings.Index(l[start:], " "); i < 0 {
				break
			}
		}
		out = append(out, strings.TrimRight(l[:start+i], " "))
		l = indent + strings.TrimLeft(l[start+i:], " ")
	}
	return strings.Join(append(out, l), "\n")
}

const statusUsage = `usage: jobvm status --project P [--repo OWNER/REPO] [--json]

The runner VMs of the install now, the jobs that wait in each repository, the
address of the console and how to log in.

Examples:
  jobvm status --project my-project
  jobvm status --project my-project --repo acme/app
`

const logsUsage = `usage: jobvm logs JOB --project P [--since 7d] [--all] [--full]

The reason why a job waits or failed, the next step, and the log of its VM.
JOB is a job ID, the address of the job page on GitHub, or the name of a VM.

Examples:
  jobvm logs 12345678901 --project my-project
  jobvm logs https://github.com/acme/app/actions/runs/7/job/99 --project P
  jobvm logs 12345678901 --project my-project --full   (an archive)

Exit codes: 0 good, 1 JobVM does not know the job, 2 an error.
`

const costUsage = `usage: jobvm cost --project P [--since 7d] [--by repo|workflow|day] [--json]
       jobvm cost --real --project P [--by repo|workflow|day|job]
       jobvm cost report --project P [--since 7d]

The estimated cost of the jobs, and the cost of the same time on runners of
GitHub. --since counts back from now, to the second.

"jobvm cost report" is faster. It reads the console, counts full UTC days, and
tells why the cost changed. --real compares with your cloud bill.

Examples:
  jobvm cost --project my-project
  jobvm cost --project my-project --since 30d --by workflow
`

const upgradeUsage = `usage: jobvm upgrade [--to VERSION] [--dir DIR] [--dry-run] --project P

The plan of an upgrade: the checks, the steps, and the notes to read before
the apply. --notes prints all release notes. The command changes main.tf only
(never with --dry-run), and it applies nothing.

It reads the install from ./jobvm-install/main.tf, and asks before it changes
that file. With --dir, it changes the file with no question.

Examples:
  jobvm upgrade --dry-run                    (reads ./jobvm-install/main.tf)
  jobvm upgrade --dir jobvm-install

Exit codes: 0 main.tf has the new version, or a dry run, or nothing to do.
1 a check blocks the upgrade. 2 an error. 3 main.tf did not change: no
terminal for the question, an answer other than yes, or no folder.
`

const versionUsage = `usage: jobvm version [--project P] [--json]

The version of this CLI. With --project, also the version of each part of the
install.

Example:
  jobvm version --project my-project

Exit codes: 0 good, 1 the parts have different versions, 2 an error.
`

const attestUsage = `usage: jobvm attest verify --key PUB.pem [flags] ENVELOPE.intoto.jsonl

Checks the signature of the attestation of a job, and the values that you
give. It reads files only, and calls no cloud API.

Example:
  jobvm attest verify --key pub.pem --repo acme/app --artifact app.tar.gz \
    job.intoto.jsonl

Exit codes: 0 all is correct, 1 a check failed, 2 wrong input.
`

const pricesUsage = `usage: jobvm prices [--region R1,R2] [--json]
       jobvm prices --project P --pricing-table PROJECT.DATASET.TABLE

The prices of the VMs and disks that the estimates of JobVM use: list prices,
or with --pricing-table the prices of your billing account.

Example:
  jobvm prices --region us-central1,europe-west4
`

const setupUsage = `usage: jobvm setup gitlab --project P [--tag T] [--yes] [flags]

Prints the plan of the GitLab runners (preview). With --yes, the controller
makes the runners and stores their tokens.

Example:
  jobvm setup gitlab --project my-project --tag jobvm/cpu=4
`
