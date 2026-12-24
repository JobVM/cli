// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// TestInstallOldTool: jobvm install stops before the first change when
// Terraform or OpenTofu is too old for the module.
func TestInstallOldTool(t *testing.T) {
	setVersion(t, "0.2.0")
	for _, tc := range []struct {
		tool, version string
		ok            bool
	}{
		{"terraform", "1.8.5", false},
		{"tofu", "1.8.0", false},
		{"terraform", "0.15.5", false},
		{"terraform", "1.9.0", true},
		{"tofu", "1.10.0-beta1", true},
		{"terraform", "2.0.0", true},
		{"terraform", "", true}, // not known: init checks it
	} {
		t.Run(tc.tool+" "+tc.version, func(t *testing.T) {
			f, r, _ := installFakes(t, "")
			iacVersion = func(_ context.Context, bin string) string {
				if bin != tc.tool {
					t.Errorf("asked %q", bin)
				}
				return tc.version
			}
			var out bytes.Buffer
			code, err := run(context.Background(), installArgs(t.TempDir(), "--yes", "--iac", tc.tool), &out)
			if tc.ok {
				if err != nil {
					t.Errorf("err %v", err)
				}
				return
			}
			if code != 2 || err == nil || !strings.Contains(err.Error(), tc.version) || !strings.Contains(err.Error(), "1.9 or later. Fix: install") {
				t.Errorf("code %d, err %v", code, err)
			}
			if len(f.calls)+len(f.enabled)+len(r.calls) != 0 {
				t.Errorf("calls %v %v %v", f.calls, f.enabled, r.calls)
			}
		})
	}
}

// TestMinIaCVersion: the version of the check is the version in the
// main.tf of jobvm init.
func TestMinIaCVersion(t *testing.T) {
	b, err := os.ReadFile("testdata/gcp-release/main.tf.golden")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `required_version = ">= 1.9"`) || minIaCMinor != 9 {
		t.Error("required_version and minIaCMinor differ")
	}
}

// TestNoGitMessage: a computer with no git gets the fix for git, not a
// hint about the network.
func TestNoGitMessage(t *testing.T) {
	setVersion(t, "0.2.0")
	t.Setenv("PATH", t.TempDir())
	o := &initOpts{IaC: "terraform", ModuleSource: "git::https://github.com/acme/module.git?ref=v0.2.0"}
	err := o.checkModuleSource(context.Background(), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "git is not on PATH. Fix: install git") || strings.Contains(err.Error(), "network") {
		t.Errorf("err %v", err)
	}
}

// TestProjectIDMessage: the error of a wrong --project tells the form of a
// project ID and how to find it.
func TestProjectIDMessage(t *testing.T) {
	for _, args := range [][]string{
		{"install", "--owner", "acme", "--project", "123456789"},
		{"doctor", "--project", "My Project"},
	} {
		t.Setenv("PATH", t.TempDir()) // the flags come before the look for the tool
		var out bytes.Buffer
		_, err := run(context.Background(), args, &out)
		if err == nil || !strings.Contains(err.Error(), "not the project name or number") || !strings.Contains(err.Error(), "gcloud projects list") {
			t.Errorf("%v: err %v", args, err)
		}
	}
}

// TestNextStepsOneFolder: the steps of jobvm init do not change the folder
// of the shell. Until 1.2.1 one step had "cd DIR", and the later steps
// with --tf DIR and -chdir=DIR then failed.
func TestNextStepsOneFolder(t *testing.T) {
	o := &initOpts{Provider: "gcp", Project: "acme-ci-123", Region: "us-central1", Name: "jobvm", Owner: "acme", Auth: "app", Dir: "my dir", IaC: "tofu"}
	s := strings.Join(o.nextSteps(), "\n")
	if strings.Contains(s, "cd ") || !strings.Contains(s, "tofu -chdir='my dir' init && tofu -chdir='my dir' plan -out tfplan. Read the plan, then: tofu -chdir='my dir' apply tfplan") {
		t.Errorf("steps:\n%s", s)
	}
}

// TestInitUnknownRegion: a region that is not in the price data gives a
// warning and no error, because Google adds regions.
func TestInitUnknownRegion(t *testing.T) {
	for region, warn := range map[string]bool{"us-centrl1": true, "us-central1": false, "europe-west4": false} {
		var out bytes.Buffer
		args := []string{"init", "--yes", "--no-doctor", "--dir", t.TempDir(), "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme", "--region", region}
		if code, err := run(context.Background(), args, &out); code != 0 || err != nil {
			t.Errorf("%s: code %d, err %v", region, code, err)
		}
		if got := strings.Contains(out.String(), "WARNING: --region"); got != warn {
			t.Errorf("%s: warning %v, want %v:\n%s", region, got, warn, out.String())
		}
	}
}

// TestUninstallNoLogin: no login gives exit code 2, as in the other
// commands.
func TestUninstallNoLogin(t *testing.T) {
	old := uninstallAPI
	t.Cleanup(func() { uninstallAPI = old })
	uninstallAPI = func(context.Context, string) (gcpdoctor.API, error) { return nil, errors.New("no Google credentials") }
	var out bytes.Buffer
	if code, err := run(context.Background(), []string{"uninstall", "--dry-run", "--project", "acme-ci-123"}, &out); code != 2 || err == nil {
		t.Errorf("code %d, err %v", code, err)
	}
}
