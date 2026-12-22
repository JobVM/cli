// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

// The github_host in the operator's own main.tf counts as a host that the
// operator set: the CLI then sends GH_ENTERPRISE_TOKEN to it.
func TestTFHostIsOperatorHost(t *testing.T) {
	dir := t.TempDir()
	tf := "module \"jobvm\" {\n  source = \"x\"\n  github_host     = \"ghe.example.com\" # the GHES host\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(tf), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := tfGitHubHost(dir); got != "ghe.example.com" {
		t.Fatalf("tfGitHubHost = %q", got)
	}
	if got := tfGitHubHost(t.TempDir()); got != "" {
		t.Fatalf("no main.tf: %q", got)
	}
	if got := tfGitHubHost(""); got != "" {
		t.Fatalf("no dir: %q", got)
	}

	t.Setenv("JOBVM_GITHUB_HOST", "")
	t.Setenv("GITHUB_API_URL", "")
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GH_ENTERPRISE_TOKEN", "ghes-env-token")
	t.Setenv("PATH", t.TempDir()) // no gh
	h, err := cliHost("ghe.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if tok := githubTokenFor(context.Background(), h, dir); tok != "ghes-env-token" {
		t.Fatalf("main.tf host: token %q, want the GH_ENTERPRISE_TOKEN", tok)
	}
	// A main.tf with another host does not make the install host trusted.
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "main.tf"), []byte("github_host = \"evil.example.com\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tok := githubTokenFor(context.Background(), h, other); tok != "" {
		t.Fatalf("other main.tf host: token %q, want none", tok)
	}
	if tok := githubTokenFor(context.Background(), h, ""); tok != "" {
		t.Fatalf("no main.tf: token %q, want none", tok)
	}
}

// For a GHES host with no token, the fix names the two ways to give one.
func TestCLITokenFixGHES(t *testing.T) {
	g := &core.GitHubChecks{Install: &provider.Install{}, CLIHost: "ghe.example.com"}
	var r provider.Result
	for _, c := range g.Checks() {
		if c.ID == "gh.cli-token" {
			r = c.Run(context.Background())
		}
	}
	for _, want := range []string{"gh auth login --hostname ghe.example.com", "JOBVM_GITHUB_HOST=ghe.example.com"} {
		if !strings.Contains(r.Fix, want) {
			t.Fatalf("fix %q: want %q", r.Fix, want)
		}
	}
}
