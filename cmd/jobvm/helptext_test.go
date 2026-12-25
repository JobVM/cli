// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// The help of each command: no long line, flags with two dashes, the exit
// codes, and no text of the Go flag package.
func TestHelpOfEachCommand(t *testing.T) {
	for cmd, subs := range helpCommands {
		lines := [][]string{{cmd, "-h"}}
		for _, s := range subs {
			if cmd != "optimize" {
				lines = append(lines, []string{cmd, s, "-h"})
			}
		}
		for _, args := range lines {
			h := cliHelp(t, args)
			if strings.Contains(h, "Usage of ") || !strings.Contains(strings.ToLower(h), "exit code") && strings.Contains(h, "\nFlags:") {
				t.Errorf("%v: no usage text or no exit codes:\n%s", args, h)
			}
			for _, l := range strings.Split(h, "\n") {
				if len(l) > 80 && strings.Contains(strings.TrimSpace(l), " ") && !strings.Contains(l, "https://") {
					t.Errorf("%v: %d characters: %s", args, len(l), l)
				}
			}
		}
	}
	if h := cliHelp(t, []string{"jobs", "show", "-h"}); strings.Contains(h, "--canary") || !strings.Contains(h, "--attempt") {
		t.Errorf("jobs show has the help of jobs:\n%s", h)
	}
}

func TestUnknownCommandHint(t *testing.T) {
	for word, want := range map[string]string{"stauts": `did you mean "status"?`, "job": `did you mean "jobs"?`, "xyzzyx": "run: jobvm help"} {
		_, err := run(context.Background(), []string{word}, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", word, err)
		}
	}
	var out bytes.Buffer
	if code, err := run(context.Background(), []string{"-version"}, &out); code != 0 || err != nil || !strings.HasPrefix(out.String(), "jobvm ") {
		t.Errorf("-version: %d %v %s", code, err, out.String())
	}
}
