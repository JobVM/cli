// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func migrateRepo(t *testing.T) (dir, file string) {
	t.Helper()
	dir = t.TempDir()
	wf := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(wf, "ci.yml")
	src := "jobs:\n  a:\n    runs-on: ubuntu-latest\n  b:\n    runs-on: ${{ matrix.os }}\n  c:\n    runs-on: blacksmith-4vcpu-ubuntu-2404\n"
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir, file
}

func TestMigrateDiffThenWrite(t *testing.T) {
	dir, file := migrateRepo(t)
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"migrate", "--dir", dir}, &out)
	if err != nil || code != 1 {
		t.Fatalf("diff run: code %d, err %v\n%s", code, err, out.String())
	}
	s := out.String()
	for _, want := range []string{
		"--- a/.github/workflows/ci.yml",
		"-    runs-on: ubuntu-latest",
		"+    runs-on: jobvm/cpu=2",
		"+    runs-on: jobvm/cpu=4",
		"2 changes in 1 file",
		"Not mapped (1)",
		".github/workflows/ci.yml:5: ${{ matrix.os }}",
		"--write",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("output does not contain %q:\n%s", want, s)
		}
	}
	if b, _ := os.ReadFile(file); strings.Contains(string(b), "jobvm") {
		t.Error("the diff run changed the file")
	}

	out.Reset()
	code, err = run(context.Background(), []string{"migrate", "--dir", dir, "--write"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("write run: code %d, err %v\n%s", code, err, out.String())
	}
	b, _ := os.ReadFile(file)
	if !strings.Contains(string(b), "runs-on: jobvm/cpu=4\n") || strings.Contains(string(b), "ubuntu-latest") {
		t.Errorf("file after --write:\n%s", b)
	}

	out.Reset()
	code, err = run(context.Background(), []string{"migrate", "--dir", dir}, &out)
	if err != nil || code != 0 || !strings.Contains(out.String(), "0 changes") {
		t.Errorf("second run: code %d, err %v\n%s", code, err, out.String())
	}
}

func TestMigrateJSONAndFlags(t *testing.T) {
	dir, _ := migrateRepo(t)
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"migrate", "--dir", dir, "--json",
		"--from", "github", "--standard-cpu", "4", "--full-image"}, &out)
	if err != nil || code != 1 {
		t.Fatalf("code %d, err %v\n%s", code, err, out.String())
	}
	var rep struct {
		Changes []struct {
			File, Old, New, Source, Note string
			Line                         int
		} `json:"changes"`
		NotMapped []struct {
			File, Value, Reason string
			Line                int
		} `json:"not_mapped"`
		Files   int  `json:"files_changed"`
		Written bool `json:"written"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if len(rep.Changes) != 1 || rep.Changes[0].New != "jobvm/image=full/cpu=4" || rep.Changes[0].Line != 3 ||
		rep.Changes[0].File != ".github/workflows/ci.yml" || rep.Changes[0].Note == "" {
		t.Errorf("changes: %+v", rep.Changes)
	}
	if len(rep.NotMapped) != 1 || rep.NotMapped[0].Line != 5 || rep.Files != 1 || rep.Written {
		t.Errorf("report: %+v", rep)
	}
}

// runsOnRepo writes a checkout with a RunsOn job and the main.tf of
// jobvm init in a second folder.
func runsOnRepo(t *testing.T) (dir, tfDir string) {
	t.Helper()
	dir = t.TempDir()
	wf := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wf, 0o755); err != nil {
		t.Fatal(err)
	}
	src := "jobs:\n  a:\n    runs-on: runs-on=${{ github.run_id }}/runner=2cpu-linux-x64\n"
	if err := os.WriteFile(filepath.Join(wf, "ci.yml"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	tfDir = t.TempDir()
	if code, err := run(context.Background(), []string{"init", "--yes", "--no-doctor", "--dir", tfDir, "--provider", "gcp", "--project", "acme-ci-123", "--owner", "acme"}, &bytes.Buffer{}); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	return dir, tfDir
}

// With RunsOn labels in the workflows, jobvm migrate --write sets
// runson_labels = true in the main.tf of --tf, and says so.
func TestMigrateRunsOnConfig(t *testing.T) {
	dir, tfDir := runsOnRepo(t)
	tf := filepath.Join(tfDir, "main.tf")
	before, _ := os.ReadFile(tf)
	if strings.Contains(string(before), "\n  runson_labels = true") {
		t.Fatal("jobvm init sets runson_labels = true")
	}

	// No --write: the config does not change; the output says what --write does.
	var out bytes.Buffer
	if _, err := run(context.Background(), []string{"migrate", "--dir", dir, "--tf", tfDir}, &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(tf); string(b) != string(before) {
		t.Error("main.tf changed without --write")
	}
	if !strings.Contains(out.String(), "runson_labels = true") || !strings.Contains(out.String(), "--write") {
		t.Errorf("no runson_labels note:\n%s", out.String())
	}

	out.Reset()
	if code, err := run(context.Background(), []string{"migrate", "--dir", dir, "--tf", tfDir, "--write"}, &out); code != 0 || err != nil {
		t.Fatalf("%d %v\n%s", code, err, out.String())
	}
	b, _ := os.ReadFile(tf)
	if n := strings.Count(string(b), "\n  runson_labels = true"); n != 1 {
		t.Errorf("main.tf has %d active runson_labels lines:\n%s", n, b)
	}
	if strings.Contains(string(b), "# runson_labels = ") {
		t.Error("main.tf still has the runson_labels knob")
	}
	if s := out.String(); !strings.Contains(s, "set runson_labels = true in "+tf) {
		t.Errorf("no message:\n%s", s)
	}

	// A second run changes nothing.
	out.Reset()
	if _, err := run(context.Background(), []string{"migrate", "--dir", dir, "--tf", tfDir, "--write"}, &out); err != nil {
		t.Fatal(err)
	}
	if b2, _ := os.ReadFile(tf); string(b2) != string(b) {
		t.Error("second run changed main.tf")
	}

	// Without --tf: the output tells the user to set it.
	out.Reset()
	dir2, _ := runsOnRepo(t)
	if _, err := run(context.Background(), []string{"migrate", "--dir", dir2, "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var rep struct {
		RunsOn bool `json:"runson_labels"`
	}
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || !rep.RunsOn {
		t.Errorf("json: %v %+v\n%s", err, rep, out.String())
	}

	// No RunsOn label: no note and no change.
	gh, _ := migrateRepo(t)
	out.Reset()
	if _, err := run(context.Background(), []string{"migrate", "--dir", gh, "--tf", tfDir, "--write"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "runson_labels") {
		t.Errorf("note without RunsOn labels:\n%s", out.String())
	}
}

// setRunsOnLabels also works on a main.tf without the knob line.
func TestSetRunsOnLabels(t *testing.T) {
	p := filepath.Join(t.TempDir(), "main.tf")
	src := "module \"jobvm\" {\n  source = \"x\"\n}\n"
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := setRunsOnLabels(p)
	if err != nil || !changed {
		t.Fatal(changed, err)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "module \"jobvm\" {\n  runson_labels = true") {
		t.Errorf("%s", b)
	}
	if err := os.WriteFile(p, []byte("resource \"x\" \"y\" {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := setRunsOnLabels(p); err == nil {
		t.Error("no module block: no error")
	}
}

func TestMigrateBadFlags(t *testing.T) {
	var out bytes.Buffer
	if code, err := run(context.Background(), []string{"migrate", "--from", "travis"}, &out); err == nil || code != 2 {
		t.Errorf("--from travis: code %d, err %v", code, err)
	}
	if code, err := run(context.Background(), []string{"migrate", "--standard-cpu", "0"}, &out); err == nil || code != 2 {
		t.Errorf("--standard-cpu 0: code %d, err %v", code, err)
	}
	if code, err := run(context.Background(), []string{"migrate", "--dir", t.TempDir()}, &out); err == nil || code != 2 {
		t.Errorf("no workflows: code %d, err %v", code, err)
	}
}
