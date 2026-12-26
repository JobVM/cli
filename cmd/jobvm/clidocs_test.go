// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// TestCLIDocsMatchFlags fails when docs/cli.md or docs/doctor-checks.md
// names a command or a flag that the CLI does not have. It reads the help text of each
// command ("-h"), so a flag that the code defines is always known.

import (
	"bytes"
	"context"
	"os"
	"regexp"
	"strings"
	"testing"
)

// cliSubs lists the sub-commands of the commands that have them.
var cliSubs = map[string][]string{
	"quota":     {"plan", "request", "status"},
	"spend":     {"status", "resume"},
	"control":   {"status", "set-mode"},
	"cost":      {"report"},
	"jobs":      {"show", "rerun"},
	"markers":   {"list", "show", "add", "remove", "ignore", "use"},
	"repos":     {"show"},
	"license":   {"status", "extend", "install"},
	"telemetry": {"show", "history"},
	"cache":     {"report"},
	"attest":    {"verify"},
	"setup":     {"gitlab"},
}

var (
	helpFlagLine = regexp.MustCompile(`(?m)^\s+-{1,2}([A-Za-z][A-Za-z0-9-]*)`)
	docFlagWord  = regexp.MustCompile("(?:^|[\\s`(\\[])(--[a-z][a-z0-9-]*)")
)

// cliFlags returns the flag names of a command and of its sub-commands.
func cliFlags(t *testing.T, cmd string) map[string]bool {
	t.Helper()
	set := map[string]bool{}
	for _, args := range append([][]string{{cmd}}, subArgs(cmd)...) {
		for _, m := range helpFlagLine.FindAllStringSubmatch(cliHelp(t, append(args, "-h")), -1) {
			set[m[1]] = true
		}
	}
	set["h"], set["help"] = true, true
	return set
}

// cliHelp returns the help text of one command. A flag set without
// SetOutput writes it to os.Stderr, so the function reads both.
func cliHelp(t *testing.T, args []string) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "help")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	old := os.Stderr
	os.Stderr = f
	var buf bytes.Buffer
	_, _ = run(context.Background(), args, &buf)
	os.Stderr = old
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return buf.String() + string(b)
}

func subArgs(cmd string) [][]string {
	var r [][]string
	for _, s := range cliSubs[cmd] {
		r = append(r, []string{cmd, s})
	}
	return r
}

func TestCLIDocsMatchFlags(t *testing.T) {
	needSourceRepo(t)
	raw, err := os.ReadFile("../../../docs/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	// All flags of all commands, for the text that names no command.
	all := map[string]bool{}
	cmds := []string{"install", "apply", "init", "doctor", "status", "console", "overview", "github", "capacity", "jobs", "repos", "alerts", "report", "fleet", "settings", "audit", "logs", "upgrade", "cost", "trends",
		"quota", "spend", "control", "usage", "license", "events", "timeline",
		"rightsize", "cache", "insights", "optimize", "markers", "migrate", "uninstall", "mcp",
		"telemetry", "prices", "attest", "setup", "version"}
	byCmd := map[string]map[string]bool{}
	for _, c := range cmds {
		byCmd[c] = cliFlags(t, c)
		for f := range byCmd[c] {
			all[f] = true
		}
	}
	inFence, inCommands := false, false
	rows := map[string]string{}
	section := "" // the command of a heading "## `jobvm C`" or "### `jobvm C`"
	for i, line := range strings.Split(string(raw), "\n") {
		n := i + 1
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if strings.HasPrefix(line, "## ") {
			inCommands = line == "## Commands"
		}
		if strings.HasPrefix(line, "## ") || strings.HasPrefix(line, "### ") {
			section = ""
			if _, h, ok := strings.Cut(line, "# `jobvm "); ok {
				section = strings.Fields(strings.Trim(h, "`"))[0]
				if byCmd[section] == nil {
					t.Errorf("cli.md:%d: the CLI has no command %q", n, section)
				}
			}
		}
		if section != "" {
			rows[section] += line + "\n"
		}
		// The sections of real runs quote the output of old builds.
		if strings.HasPrefix(line, "## Real run") {
			break
		}
		allowed := all
		if section != "" {
			allowed = byCmd[section]
		}
		if inCommands && strings.HasPrefix(line, "| `jobvm ") {
			col := line[3:]
			col = col[:strings.Index(col, "`")]
			fields := strings.Fields(col)
			if len(fields) < 2 {
				t.Errorf("cli.md:%d: no command name", n)
				continue
			}
			c := fields[1]
			set, ok := byCmd[c]
			if !ok {
				t.Errorf("cli.md:%d: the CLI has no command %q", n, c)
				continue
			}
			allowed = set
			rows[c] += line
			// Shared flags are in the help of each command that uses them.
		}
		// A gcloud command has flags of gcloud.
		if strings.Contains(line, "gcloud ") {
			continue
		}
		for _, m := range docFlagWord.FindAllStringSubmatch(line, -1) {
			name := strings.TrimPrefix(m[1], "--")
			if !allowed[name] {
				t.Errorf("cli.md:%d: the CLI has no flag --%s here", n, name)
			}
		}
	}
	// docs/doctor-checks.md names only flags that exist, too.
	raw, err = os.ReadFile("../../../docs/doctor-checks.md")
	if err != nil {
		t.Fatal(err)
	}
	for i, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, "gcloud ") {
			continue
		}
		for _, m := range docFlagWord.FindAllStringSubmatch(line, -1) {
			if !all[strings.TrimPrefix(m[1], "--")] {
				t.Errorf("doctor-checks.md:%d: the CLI has no flag %s", i+1, m[1])
			}
		}
	}
	// Each flag of a command is in the row or in the section of the
	// command. The commands below list their flags in a table.
	shared := map[string]bool{"project": true, "region": true, "name": true, "repo": true, "provider": true, "h": true, "help": true}
	for _, c := range cmds {
		if c == "doctor" || c == "init" || c == "migrate" {
			continue
		}
		for f := range byCmd[c] {
			if !shared[f] && !strings.Contains(rows[c], "--"+f) {
				t.Errorf("cli.md: the row and the section of %q do not name the flag --%s", c, f)
			}
		}
	}
}
