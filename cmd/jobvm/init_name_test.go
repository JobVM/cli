// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// TestInitName checks the install name rules of jobvm init against the
// Terraform module: the regex of variable "name", the bucket precondition
// and the GCP name limits.
func TestInitName(t *testing.T) {
	p30 := "a" + strings.Repeat("b", 28) + "c" // a project ID of 30 characters
	cases := []struct {
		name, project string
		ok            bool
	}{
		{"jobvm", "acme-ci-123", true},
		{"a", "acme-ci-123", true},
		{"jobvm-byo-1234567", "acme-ci-123", true}, // 17
		{strings.Repeat("a", 19), "acme-ci-123", true},
		{strings.Repeat("a", 20), "acme-ci-123", false}, // service account ID
		{strings.Repeat("a", 15), p30, true},
		{strings.Repeat("a", 16), p30, false}, // bucket name
		{"1jobvm", "acme-ci-123", false},
		{"Jobvm", "acme-ci-123", false},
		{"job_vm", "acme-ci-123", false},
		{"", "acme-ci-123", false},
	}
	for _, tc := range cases {
		err := checkGCPName(tc.name, tc.project)
		if (err == nil) != tc.ok {
			t.Errorf("%q in %q: %v", tc.name, tc.project, err)
		}
		if err != nil {
			continue
		}
		// The names that the module makes fit the GCP limits.
		if n := len(tc.name + "-controller"); n > 30 {
			t.Errorf("%q: service account ID has %d characters", tc.name, n)
		}
		if n := len(tc.name + "-artifacts-" + tc.project + "-abcdef"); n > 63 {
			t.Errorf("%q: bucket name has %d characters", tc.name, n)
		}
	}

	// The CLI and the module have the same rules.
	if sourceRepo() && !strings.Contains(mustRead(t, filepath.Join(moduleDir, "variables.tf")), `can(regex("`+reName.String()+`", var.name))`) {
		t.Errorf("variables.tf: variable name has no validation with the regex %s", reName)
	}
	if !reName.MatchString(strings.Repeat("a", provider.InstallMaxLen)) || reName.MatchString(strings.Repeat("a", provider.InstallMaxLen+1)) {
		t.Errorf("reName %s and provider.InstallMaxLen %d differ", reName, provider.InstallMaxLen)
	}
	if sourceRepo() && !strings.Contains(mustRead(t, filepath.Join(moduleDir, "main.tf")), fmt.Sprintf("length(var.name) + length(var.project_id) <= %d", gcpNameProjectMax)) {
		t.Errorf("main.tf: the artifacts bucket has no precondition with the limit %d", gcpNameProjectMax)
	}

	// jobvm init refuses a name that is too long for the project.
	args := []string{"init", "--yes", "--no-doctor", "--dir", t.TempDir(), "--provider", "gcp", "--project", p30, "--owner", "acme", "--name", strings.Repeat("a", 16)}
	if code, err := run(context.Background(), args, &bytes.Buffer{}); code == 0 || err == nil || !strings.Contains(err.Error(), "45") {
		t.Errorf("long name: %d %v", code, err)
	}
}

// TestInitOutputs checks the outputs that jobvm init writes: each one is
// an output of the module, and each output that the docs read is written.
func TestInitOutputs(t *testing.T) {
	needSourceRepo(t)
	reOut := regexp.MustCompile(`(?m)^output "([a-z0-9_]+)"`)
	module := map[string]bool{}
	files, err := filepath.Glob(filepath.Join(moduleDir, "*.tf"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		for _, m := range reOut.FindAllStringSubmatch(mustRead(t, f), -1) {
			module[m[1]] = true
		}
	}
	if len(module) < 10 {
		t.Fatalf("only %d module outputs parsed", len(module))
	}
	// The docs read an output with "output [-raw|-json] NAME" or name it
	// as "output `NAME`".
	reRead := regexp.MustCompile("output (?:-raw |-json )?`?([a-z][a-z0-9_]+)")
	docs := []string{"README.md", "docs/ai/gcp.md", "docs/egress.md", "docs/docker-cache.md", "docs/github-apps.md"}
	for _, auth := range []string{"app", "token"} {
		o := &initOpts{Provider: "gcp", Project: "acme-ci-123", Owner: "acme", Name: "jobvm", Auth: auth}
		if err := o.complete(); err != nil {
			t.Fatal(err)
		}
		written := map[string]bool{}
		for _, m := range reOut.FindAllStringSubmatch(gcpMainTF(o, moduleKnobs), -1) {
			written[m[1]] = true
			if !module[m[1]] {
				t.Errorf("%s: output %s is not a module output", auth, m[1])
			}
		}
		if written["setup_url"] != (auth == "app") {
			t.Errorf("%s: setup_url written %v", auth, written["setup_url"])
		}
		for _, f := range docs {
			for _, m := range reRead.FindAllStringSubmatch(mustRead(t, filepath.Join("../../..", f)), -1) {
				// setup_url exists only with a GitHub App.
				if module[m[1]] && !written[m[1]] && m[1] != "setup_url" {
					t.Errorf("%s reads the output %s, but jobvm init does not write it", f, m[1])
				}
			}
		}
	}
	if strings.Contains(mustRead(t, "../../../docs/ai/gcp.md"), `output "console_url"`) {
		t.Error("docs/ai/gcp.md still tells the user to add the console_url output")
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
