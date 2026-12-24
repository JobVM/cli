// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"slices"
	"strings"
)

// helpCommands has each command, with its subcommands. "jobvm help" knows
// only these words. TestHelpKnowsEachCommand compares it with dispatch.
var helpCommands = map[string][]string{
	"attest":    {"verify"},
	"cache":     {"report"},
	"control":   {"status", "set-mode"},
	"cost":      nil,
	"doctor":    nil,
	"events":    nil,
	"init":      nil,
	"insights":  nil,
	"install":   nil,
	"license":   {"status", "extend", "install"},
	"logs":      nil,
	"mcp":       nil,
	"migrate":   nil,
	"optimize":  {"list", "show", "accept", "dismiss", "fixed", "reopen", "pr"},
	"prices":    nil,
	"quota":     {"plan", "request", "status"},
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
		return nil, fmt.Errorf("help: unknown command %q. For the list, run: jobvm help", cmd)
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
