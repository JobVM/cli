// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// --env writes the env of the install: the Terraform variable for gcp,
// JOBVM_ENV for homelab. The preflight command has --env too.
func TestInitEnv(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	args := []string{"init", "--yes", "--no-doctor", "--dir", dir, "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme", "--name", "ci", "--env", "staging"}
	if code, err := run(context.Background(), args, &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	b, _ := os.ReadFile(filepath.Join(dir, "main.tf"))
	if !strings.Contains(string(b), "  env              = \"staging\"\n") {
		t.Errorf("main.tf has no env line:\n%s", b)
	}
	if strings.Contains(string(b), "# env = ") {
		t.Error("main.tf still has the env knob")
	}
	if !strings.Contains(out.String(), "--name ci --env staging --stage preflight") {
		t.Errorf("the preflight command has no --env:\n%s", out.String())
	}
	// A job without env=staging goes to the install with the default
	// env, so the first-job step must name the env.
	if !strings.Contains(out.String(), "runs-on: jobvm/cpu=2/env=staging,") {
		t.Errorf("the first-job step has no env label:\n%s", out.String())
	}

	dir = t.TempDir()
	args = []string{"init", "--yes", "--no-doctor", "--dir", dir, "--provider", "homelab", "--owner", "acme", "--env", "lab"}
	if code, err := run(context.Background(), args, &bytes.Buffer{}); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	b, _ = os.ReadFile(filepath.Join(dir, "jobvm.env"))
	o := &initOpts{Provider: "gcp"}
	for env, want := range map[string]string{"": "jobvm/cpu=2", "production": "jobvm/cpu=2", "lab": "jobvm/cpu=2/env=lab"} {
		o.Env = env
		if got := o.runsOn(); got != want {
			t.Errorf("runsOn with env %q: %q, want %q", env, got, want)
		}
	}
	if !strings.Contains(string(b), "\nJOBVM_ENV=lab\n") {
		t.Errorf("jobvm.env has no JOBVM_ENV:\n%s", b)
	}

	for _, bad := range []string{"Bad_Env", "-x", strings.Repeat("a", 33)} {
		args := []string{"init", "--yes", "--no-doctor", "--dir", t.TempDir(), "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme", "--env", bad}
		if code, err := run(context.Background(), args, &bytes.Buffer{}); code == 0 || err == nil || !strings.Contains(err.Error(), "--env") {
			t.Errorf("--env %q: %d %v", bad, code, err)
		}
	}
}

// fakeInstalls answers the install check of jobvm init with one other
// install: the default install "jobvm" with the default env.
func fakeInstalls(t *testing.T) *fakeAPI {
	t.Helper()
	f := newFakeAPI()
	f.get["https://run.googleapis.com/v2/projects/acme-ci-123/locations/us-central1/services"] = map[string]any{"services": []any{
		map[string]any{"name": "projects/acme-ci-123/locations/us-central1/services/jobvm-controller",
			"labels": map[string]any{"jobvm": "controller", "jobvm-install": "jobvm"},
			"template": map[string]any{"containers": []any{map[string]any{"image": "img", "env": []any{
				map[string]any{"name": "JOBVM_PROJECT", "value": "acme-ci-123"},
				map[string]any{"name": "GITHUB_TOKEN", "value": "ghp_PLAINTOKENVALUE"},
			}}}}},
	}}
	f.get["https://compute.googleapis.com/compute/v1/projects/acme-ci-123/aggregated/instances"] = map[string]any{"items": map[string]any{}}
	oldAPI, oldDoctor, oldLs, oldSleep := initAPI, initDoctor, gitLsRemote, initSleep
	t.Cleanup(func() { initAPI, initDoctor, gitLsRemote, initSleep = oldAPI, oldDoctor, oldLs, oldSleep })
	initAPI = func(context.Context, string) (gcpdoctor.API, error) { return f, nil }
	// No network: the default module source is reachable.
	gitLsRemote = func(context.Context, string, string) error { return nil }
	// The fake has no quotas: the quota pre-check tries again 3 times,
	// with 10 s between the tries.
	initSleep = func(time.Duration) {}
	return f
}

// A second install with the env of an install in the same project is
// refused before jobvm init writes a file.
func TestInitRefusesSameEnv(t *testing.T) {
	fakeInstalls(t)
	var doctorArgs []string
	initDoctor = func(_ context.Context, args []string, _ io.Writer) (int, error) { doctorArgs = args; return 0, nil }
	dir := t.TempDir()
	base := []string{"init", "--yes", "--dir", dir, "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme", "--name", "ci"}
	var out bytes.Buffer
	code, err := run(context.Background(), base, &out)
	if code == 0 || err == nil {
		t.Fatalf("second install with the same env accepted: %d %v", code, err)
	}
	for _, want := range []string{"refused", `install jobvm has the same env "production"`, "--env NAME"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error has no %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error()+out.String(), "ghp_PLAINTOKENVALUE") {
		t.Error("the refusal shows a secret value")
	}
	if _, err := os.Stat(filepath.Join(dir, "main.tf")); err == nil {
		t.Error("main.tf written after the refusal")
	}
	if doctorArgs != nil {
		t.Error("preflight ran after the refusal")
	}

	// Another env: accepted, and the preflight gets the env.
	code, err = run(context.Background(), append(base, "--env", "staging"), &out)
	if code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	if !strings.Contains(strings.Join(doctorArgs, " "), "--env staging") {
		t.Errorf("preflight args %v have no --env", doctorArgs)
	}
}

// When the install check cannot run (no credentials), jobvm init goes
// on and says so.
func TestInitInstallCheckUnavailable(t *testing.T) {
	fakeInstalls(t)
	initAPI = func(context.Context, string) (gcpdoctor.API, error) { return nil, fmt.Errorf("no credentials") }
	initDoctor = func(context.Context, []string, io.Writer) (int, error) { return 0, nil }
	var out bytes.Buffer
	args := []string{"init", "--yes", "--dir", t.TempDir(), "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme", "--name", "ci"}
	if code, err := run(context.Background(), args, &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	if !strings.Contains(out.String(), "install check: not done") {
		t.Errorf("no note about the install check:\n%s", out.String())
	}
}
