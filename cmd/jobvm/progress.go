// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"os"
	"strings"

	"github.com/jobvm/cli/internal/progress"
)

// stderr is the error output for the notes of the commands. main puts the
// progress line around it, so that a note does not come after the text of
// the line in the same row.
var stderr io.Writer = os.Stderr

// startProgress starts the progress line of a command on stderr
// (docs/cli.md). It returns nil, which is no line, when stdout or stderr
// is not a terminal, with --json, and for wantsProgress false.
func startProgress(args []string, stdout, stderr *os.File) *progress.Line {
	if !wantsProgress(args) || os.Getenv("TERM") == "dumb" {
		return nil
	}
	if _, ok := progress.Width(stdout); !ok {
		return nil
	}
	if _, ok := progress.Width(stderr); !ok {
		return nil
	}
	return progress.Start(stderr, func() int { n, _ := progress.Width(stderr); return n })
}

// wantsProgress tells if a command can have a progress line. "install"
// shows its own steps and the output of terraform. "mcp" is a server.
func wantsProgress(args []string) bool {
	if len(args) == 0 || args[0] == "install" || args[0] == "mcp" {
		return false
	}
	for _, a := range args[1:] {
		name, value, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if strings.HasPrefix(a, "-") && name == "json" && value != "false" {
			return false
		}
	}
	return true
}
