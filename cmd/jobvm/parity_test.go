// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/consoleapi"
	"github.com/jobvm/cli/internal/optimizewire"
)

// TestParityCommands compares consoleapi.Parity with the commands and the
// MCP tools: each one exists, and each one has a row or a reason.
func TestParityCommands(t *testing.T) {
	all := map[string]bool{} // "jobs", "jobs show"
	for cmd, subs := range helpCommands {
		all[cmd] = true
		for _, s := range subs {
			all[cmd+" "+s] = true
		}
	}
	tools := map[string]bool{}
	for _, x := range optimizewire.Tools() {
		tools[x.Name] = true
	}
	for _, x := range consoleapi.Tools {
		tools[x.Name] = true
	}
	inRow, toolRow := map[string]bool{}, map[string]bool{}
	for _, r := range consoleapi.Parity {
		for _, c := range r.CLI {
			// Text after the command is a flag: "doctor --stage github".
			name, _, _ := strings.Cut(c, " -")
			if !all[name] {
				t.Errorf("%s: no command %q", r.Feature, c)
			}
			inRow[name] = true
		}
		for _, x := range r.MCP {
			if !tools[x] {
				t.Errorf("%s: no MCP tool %q", r.Feature, x)
			}
			toolRow[x] = true
		}
	}
	for c := range consoleapi.NotInstallData {
		if !all[c] {
			t.Errorf("NotInstallData: no command %q", c)
		}
		if inRow[c] {
			t.Errorf("NotInstallData: %q has a row", c)
		}
		inRow[c] = true
	}
	for cmd, subs := range helpCommands {
		names := []string{cmd}
		if len(subs) > 0 && !inRow[cmd] {
			names = nil // only the subcommands do something
			for _, s := range subs {
				names = append(names, cmd+" "+s)
			}
		}
		for _, n := range names {
			if !inRow[n] {
				t.Errorf("the command %q has no row in consoleapi.Parity (internal/consoleapi/parity.go) and is not in NotInstallData", n)
			}
		}
		for _, s := range subs {
			if n := cmd + " " + s; !inRow[n] && !slices.Contains(names, n) {
				t.Errorf("the command %q has no row in consoleapi.Parity and is not in NotInstallData", n)
			}
		}
	}
	for x := range tools {
		if !toolRow[x] {
			t.Errorf("the MCP tool %q has no row in consoleapi.Parity", x)
		}
	}
}
