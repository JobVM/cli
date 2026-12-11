// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/internal/github"
)

// cliHost returns the GitHub host of the CLI calls (docs/ghes.md). The
// order: the environment variable JOBVM_GITHUB_HOST, then the github_host
// of the install (the controller environment that the doctor read),
// then github.com.
func cliHost(installHost string) (github.Host, error) {
	v := strings.TrimSpace(os.Getenv("JOBVM_GITHUB_HOST"))
	src := "JOBVM_GITHUB_HOST"
	if v == "" {
		v, src = installHost, "the github_host of the install"
	}
	h, err := github.ParseHost(v)
	if err != nil {
		return github.Host{}, fmt.Errorf("%s: %w", src, err)
	}
	return h, nil
}

// cliGH returns the read-only GitHub client of the CLI for a host.
// GITHUB_API_URL replaces the API URL of the host.
func cliGH(h github.Host) *core.GH {
	return core.NewGH(h, strings.TrimSpace(os.Getenv("GITHUB_API_URL")))
}

// githubToken returns the operator's GitHub token: GITHUB_TOKEN, GH_TOKEN,
// or "gh auth token" (with --hostname for a host that is not github.com).
// "" when there is none.
func githubToken(ctx context.Context, h github.Host) string {
	if t := firstEnv("GITHUB_TOKEN", "GH_TOKEN"); t != "" {
		return t
	}
	args := []string{"auth", "token"}
	if !h.IsDotcom() {
		args = append(args, "--hostname", h.Name())
	}
	out, err := exec.CommandContext(ctx, "gh", args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
