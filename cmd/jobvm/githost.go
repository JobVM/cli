// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

// githubToken returns the operator's GitHub token for the host h. ""
// when there is none.
//
// GITHUB_TOKEN and GH_TOKEN are tokens of the operator's shell, often
// for github.com. The CLI sends them only to github.com, or to a host
// that the operator set (JOBVM_GITHUB_HOST or GITHUB_API_URL in the
// operator's environment). The CLI never sends them to a host that only
// the install names: a person who can change the install could set a
// host that collects the token (audit finding A-01). The same rule
// applies to GH_ENTERPRISE_TOKEN and GITHUB_ENTERPRISE_TOKEN: the CLI
// sends them only to a host that the operator set. For a host that only
// the install names, the CLI uses "gh auth token --hostname H": gh keeps
// a token for each host, so the token is of that host.
func githubToken(ctx context.Context, h github.Host) string {
	return githubTokenFor(ctx, h, "")
}

// githubTokenFor is githubToken, but the github_host in tfDir/main.tf
// also counts as a host that the operator set. The operator wrote that
// file; the controller environment that the doctor reads is not that
// file.
func githubTokenFor(ctx context.Context, h github.Host, tfDir string) string {
	opHost := operatorHost(h)
	if !opHost && !h.IsDotcom() {
		if v := tfGitHubHost(tfDir); v != "" {
			if th, err := github.ParseHost(v); err == nil && th == h {
				opHost = true
			}
		}
	}
	if h.IsDotcom() || opHost {
		if t := firstEnv("GITHUB_TOKEN", "GH_TOKEN"); t != "" {
			return t
		}
	}
	if !h.IsDotcom() && opHost {
		if t := firstEnv("GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"); t != "" {
			return t
		}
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

// reTFGitHubHost finds the github_host argument in a main.tf.
var reTFGitHubHost = regexp.MustCompile(`(?m)^\s*github_host\s*=\s*"([^"]+)"`)

// tfGitHubHost returns the github_host value of dir/main.tf. "" when dir
// is empty, the file does not exist, or the file has no such line.
func tfGitHubHost(dir string) string {
	if dir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(dir, "main.tf"))
	if err != nil {
		return ""
	}
	m := reTFGitHubHost.FindSubmatch(b)
	if m == nil {
		return ""
	}
	return strings.TrimSpace(string(m[1]))
}

// operatorHost reports whether the operator's environment chose the
// target of the GitHub calls: JOBVM_GITHUB_HOST names the host h, or
// GITHUB_API_URL replaces the API URL.
func operatorHost(h github.Host) bool {
	if strings.TrimSpace(os.Getenv("GITHUB_API_URL")) != "" {
		return true
	}
	v := strings.TrimSpace(os.Getenv("JOBVM_GITHUB_HOST"))
	if v == "" {
		return false
	}
	oh, err := github.ParseHost(v)
	return err == nil && oh == h
}
