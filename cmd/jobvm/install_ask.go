// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

// The values that jobvm install needs and that no flag gives: from the main.tf
// of an earlier run, or from a question at a terminal.

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jobvm/cli/internal/progress"
)

// atTerminal tells if a person can answer a question. Tests replace it.
var atTerminal = func() bool {
	_, ok := progress.Width(os.Stdin)
	return ok && stdin == os.Stdin
}

// gitHubOwners are the GitHub user and the organizations of the gh CLI, to
// show in the question. nil: no gh, or no login. Tests replace it.
var gitHubOwners = func(ctx context.Context) []string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out []string
	for _, a := range [][]string{{"api", "user/orgs", "--jq", ".[].login"}, {"api", "user", "--jq", ".login"}} {
		b, err := exec.CommandContext(ctx, "gh", a...).Output()
		if err != nil {
			return out
		}
		for _, o := range strings.Fields(string(b)) {
			if reOwner.MatchString(o) {
				out = append(out, o)
			}
		}
	}
	return out
}

var reTFOwner = regexp.MustCompile(`(?m)^\s*allowed_owners\s*=\s*\[\s*"([^"$%]+)"`)

// fillMissing sets the project, the region, the owner and the name when no
// flag gives them: from an existing main.tf, else from a question at a
// terminal. set has the flags of the user. asked is true after a question.
func (i *installer) fillMissing(ctx context.Context, set map[string]bool) (asked bool, err error) {
	o := i.o
	if b, err := os.ReadFile(filepath.Join(o.Dir, "main.tf")); err == nil {
		v := mainTFValues(string(b))
		if m := reTFOwner.FindStringSubmatch(string(b)); m != nil && o.Owner == "" {
			o.Owner = m[1]
		}
		if o.Project == "" {
			o.Project = v.Project
		}
		if o.Region == "" {
			o.Region = v.Region
		}
		if !set["name"] && v.Name != "" {
			o.Name = v.Name
		}
	}
	if (o.Project != "" && o.Owner != "") || o.Yes || i.json || !atTerminal() {
		return false, nil // complete names a value that is not there
	}
	if o.IaC == "" { // before the questions, not after them
		if _, err := installIaC(); err != nil {
			return false, err
		}
	}
	in := map[string]bool{"provider": true, "auth": true, "project": o.Project != "", "region": o.Region != "", "owner": o.Owner != ""}
	if !in["owner"] {
		if owners := gitHubOwners(ctx); len(owners) > 0 {
			fmt.Fprintln(i.out, "Your GitHub organizations and your user (from gh): "+strings.Join(owners, ", "))
		}
	}
	o.in = bufio.NewReader(stdin)
	return true, ask(ctx, o, in, o.in, i.out)
}
