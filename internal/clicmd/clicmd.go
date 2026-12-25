// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package clicmd puts the flags of an install into the jobvm commands of
// a text. The texts of the doctor and of the job reasons name a command
// ("run jobvm quota plan") and do not know the install. Without --region
// and --name, the copied command reads the install "jobvm" in
// us-central1, and not the install that the text is about.
//
// Use it only for a text that JobVM writes and that the operator reads.
// Do not use it for a raw log line, or for a text on GitHub: the readers
// of a job must not see the project ID.
package clicmd

import (
	"regexp"
	"slices"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// DefaultRegion is the region of the CLI without --region.
const DefaultRegion = "us-central1"

// Install names an install for the CLI.
type Install struct {
	Project, Region, Name string
	// RegionGiven and NameGiven: the user gave the flag, so the command
	// has it also when it is the default.
	RegionGiven, NameGiven bool
}

type cliFlag struct{ name, value, placeholders string }

// flags returns the flags of a command, in order. --project has no
// default, so it is always there.
func (i Install) flags() []cliFlag {
	fs := []cliFlag{{"--project", i.Project, "PROJECT|P"}}
	if i.Region != "" && (i.RegionGiven || i.Region != DefaultRegion) {
		fs = append(fs, cliFlag{"--region", i.Region, "REGION|R"})
	}
	if i.Name != "" && (i.NameGiven || i.Name != provider.DefaultInstall) {
		fs = append(fs, cliFlag{"--name", i.Name, "NAME|N"})
	}
	return fs
}

// Flags returns the flags as one text, for example "--project p --name n".
func (i Install) Flags() string {
	if i.Project == "" {
		return ""
	}
	var out []string
	for _, f := range i.flags() {
		out = append(out, f.name+" "+core.ShellQuote(f.value))
	}
	return strings.Join(out, " ")
}

// reCommand finds the commands that read or change one install. The
// flags go after the match: Go reads no flag after the first argument,
// so a mode or a finding ID is a part of the match where the command
// takes it first.
var reCommand = regexp.MustCompile(`jobvm (?:` + strings.Join([]string{
	`control set-mode (?:active|draining|paused|MODE)`, `control status`,
	`cache report`, `quota (?:plan|request|status)`, `spend (?:status|resume)`,
	`license (?:status|extend|install)`, `telemetry (?:show|history)`, `setup gitlab`,
	`optimize (?:show|accept|dismiss|fixed|reopen|pr) [A-Za-z0-9_-]+`,
	`jobs (?:show|rerun) [0-9A-Z]+`, `repos show [A-Za-z0-9_./-]*[A-Za-z0-9_]`, `(?:doctor|console|overview|github|capacity|jobs|repos|alerts|report|fleet|settings|audit|logs|events|timeline|rightsize|mcp|cost report|cost|trends|usage|insights|optimize|quota|upgrade|uninstall)`,
}, "|") + `)\b`)

// reProse finds a text about a command: "jobvm doctor cannot see it".
var reProse = regexp.MustCompile(`^(?::| (?:cannot|does|is|sees|uses|reads|finds)\b)`)

// reEnd is the end of a command in a sentence.
var reEnd = regexp.MustCompile("[;`\"()\\n]|[.,:](?: |$)|jobvm ")

// Text returns s with the flags of the install in each jobvm command.
// A flag that a command has stays, and a placeholder (--project PROJECT)
// gets the value.
func (i Install) Text(s string) string {
	if i.Project == "" || !strings.Contains(s, "jobvm ") {
		return s
	}
	var b strings.Builder
	for {
		m := reCommand.FindStringIndex(s)
		if m == nil {
			b.WriteString(s)
			return b.String()
		}
		head, rest := s[:m[1]], s[m[1]:]
		b.WriteString(head)
		if part := m[0] > 0 && strings.ContainsRune("/-_.", rune(s[m[0]-1])); part || strings.HasPrefix(rest, "-") || reProse.MatchString(rest) {
			s = rest
			continue
		}
		args := rest
		if e := reEnd.FindStringIndex(rest); e != nil {
			args = rest[:e[0]]
		}
		s = rest[len(args):]
		for _, f := range i.flags() {
			v := core.ShellQuote(f.value)
			if !regexp.MustCompile(` ` + f.name + `[ =]`).MatchString(args) {
				b.WriteString(" " + f.name + " " + v)
				continue
			}
			args = regexp.MustCompile(` `+f.name+`[ =](?:`+f.placeholders+`)\b`).ReplaceAllLiteralString(args, " "+f.name+" "+v)
		}
		b.WriteString(args)
	}
}

// Report returns r with the flags in its fix, and in each detail that is
// a command, and in its steps and items. The other details can be log lines: they stay as they are.
func (i Install) Report(r core.Report) core.Report {
	r.Fix = i.Text(r.Fix)
	for n, d := range r.Details {
		if t := i.Text(d); strings.HasPrefix(d, "jobvm ") && t != d {
			r.Details = append(append(append([]string{}, r.Details[:n]...), t), r.Details[n+1:]...)
		}
	}
	r.Steps, r.Items = slices.Clone(r.Steps), slices.Clone(r.Items)
	for n := range r.Steps {
		r.Steps[n] = i.Text(r.Steps[n])
	}
	for n := range r.Items {
		r.Items[n].Command, r.Items[n].Note = i.Text(r.Items[n].Command), i.Text(r.Items[n].Note)
	}
	return r
}

// Reports returns the reports with the flags (Report).
func (i Install) Reports(rs []core.Report) []core.Report {
	out := make([]core.Report, len(rs))
	for n, r := range rs {
		out[n] = i.Report(r)
	}
	return out
}
