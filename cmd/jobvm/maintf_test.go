// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mainTFValues reads project_id, region and name of the module block. A
// name that main.tf does not set is the module default "jobvm". A value
// in a comment or in another block does not count.
func TestMainTFValues(t *testing.T) {
	tf := `provider "google" {
  project = "prov-proj-1"
  region  = "asia-east1"
}

module "jobvm" {
  source = "x"

  project_id     = "acme-ci-123"
  region         = "europe-west1"
  allowed_owners = ["acme"]
  # name = "commented"
}
`
	v := mainTFValues(tf)
	if v.Project != "acme-ci-123" || v.Region != "europe-west1" || v.Name != "jobvm" {
		t.Errorf("got %+v", v)
	}
	v = mainTFValues(strings.Replace(tf, "  # name = \"commented\"", "  name           = \"ci2\"", 1))
	if v.Name != "ci2" {
		t.Errorf("name: got %+v", v)
	}
	// region = var.region: not a literal, so not known.
	v = mainTFValues(strings.Replace(tf, `"europe-west1"`, "var.region", 1))
	if v.Region != "" {
		t.Errorf("var region: got %+v", v)
	}
	if v := mainTFValues("terraform {}\n"); v != (tfValues{}) {
		t.Errorf("no module block: got %+v", v)
	}
}

// A name or region line inside a nested value (worker_pools, and each other
// object of the module block) is not the name of the install.
func TestMainTFValuesNested(t *testing.T) {
	tf := `module "jobvm" {
  source = "x"

  worker_pools = [{ # {
    name         = "p1"
    region       = "asia-east1"
    token_secret = "jobvm-pool-p1-token-sha256"
  }]
  labels = { note = "a { \" b" } /* { */
  canary_note = <<-EOT
    name = "heredoc" {
  EOT
  project_id     = "acme-ci-123"
  region         = "europe-west1"
  allowed_owners = ["acme"]
}
`
	v := mainTFValues(tf)
	if want := (tfValues{Project: "acme-ci-123", Region: "europe-west1", Name: "jobvm"}); v != want {
		t.Errorf("got %+v, want %+v", v, want)
	}
	if v := mainTFValues(strings.Replace(tf, "  allowed_owners", "  name = \"ci2\"\n  allowed_owners", 1)); v.Name != "ci2" {
		t.Errorf("name after a nested name: got %+v", v)
	}
}

// A re-run of jobvm install with another --region or --name than main.tf
// stops with a clear message before any call.
func TestInstallOtherRegionOrName(t *testing.T) {
	setVersion(t, "0.2.0")
	for _, tc := range []struct {
		name, tf string
		args     []string
		want     string
	}{
		{"region", "module \"jobvm\" {\n  project_id = \"acme-ci-123\"\n  region = \"europe-west1\"\n  allowed_owners = [\"acme\"]\n}\n",
			[]string{"--region", "us-central1"}, `main.tf has region = "europe-west1", and the command has --region us-central1`},
		{"name", "module \"jobvm\" {\n  project_id = \"acme-ci-123\"\n  region = \"us-central1\"\n  allowed_owners = [\"acme\"]\n  name = \"ci2\"\n}\n",
			[]string{"--name", "jobvm"}, `main.tf has name = "ci2", and the command has --name jobvm`},
		{"default name", "module \"jobvm\" {\n  project_id = \"acme-ci-123\"\n  region = \"us-central1\"\n  allowed_owners = [\"acme\"]\n}\n",
			[]string{"--name", "ci3"}, `main.tf has name = "jobvm", and the command has --name ci3`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, r, _ := installFakes(t, "")
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(tc.tf), 0o644); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			code, err := run(context.Background(), installArgs(dir, append([]string{"--yes"}, tc.args...)...), &out)
			if code != 2 || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%d %v", code, err)
			}
			if len(r.calls) != 0 {
				t.Errorf("calls %v", r.calls)
			}
		})
	}
}

// fillFromMainTF: a flag that the user did not set takes the value of
// main.tf. An explicit flag always wins. The note names main.tf and the
// values that came from it.
func TestDoctorFillFromMainTF(t *testing.T) {
	dir := t.TempDir()
	tf := "module \"jobvm\" {\n  project_id = \"acme-ci-123\"\n  region = \"europe-west1\"\n  name = \"ci2\"\n  allowed_owners = [\"acme\"]\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(tf), 0o644); err != nil {
		t.Fatal(err)
	}
	c := common{name: "jobvm"}
	note := fillFromMainTF(&c, map[string]bool{}, dir)
	if c.project != "acme-ci-123" || c.region != "europe-west1" || c.name != "ci2" {
		t.Errorf("got %+v", c)
	}
	want := "read from " + filepath.Join(dir, "main.tf") + ": --project acme-ci-123, --region europe-west1, --name ci2"
	if note != want {
		t.Errorf("note %q, want %q", note, want)
	}
	// Explicit flags win; the env value of a flag that is not set loses.
	c = common{project: "flag-proj-1", region: "us-east1", name: "jobvm"}
	note = fillFromMainTF(&c, map[string]bool{"project": true}, dir)
	if c.project != "flag-proj-1" || c.region != "europe-west1" || c.name != "ci2" {
		t.Errorf("got %+v", c)
	}
	if strings.Contains(note, "--project") || !strings.Contains(note, "--region europe-west1") {
		t.Errorf("note %q", note)
	}
	// All flags set: no change and no note.
	c = common{project: "p-proj-1", region: "us-east1", name: "x"}
	if note := fillFromMainTF(&c, map[string]bool{"project": true, "region": true, "name": true}, dir); note != "" || c.region != "us-east1" {
		t.Errorf("note %q, %+v", note, c)
	}
	// No main.tf: no change.
	c = common{name: "jobvm"}
	if note := fillFromMainTF(&c, map[string]bool{}, t.TempDir()); note != "" || c.project != "" {
		t.Errorf("note %q, %+v", note, c)
	}
}

// A module block in a comment or in a heredoc before the real one does not
// count, and a template is not a literal value.
func TestMainTFValuesOldBlock(t *testing.T) {
	const module = "module \"jobvm\" {\n  project_id = \"%s\"\n  region = \"us-central1\"\n}\n"
	good := strings.Replace(module, "%s", "new-1", 1)
	old := strings.Replace(module, "%s", "old-1", 1)
	want := tfValues{Project: "new-1", Region: "us-central1", Name: "jobvm"}
	for _, tf := range []string{"/*\n" + old + "*/\n" + good, "locals {\n  x = <<EOT\n" + old + "EOT\n}\n" + good, "# \"\n// {\n" + good} {
		if v := mainTFValues(tf); v != want {
			t.Errorf("got %+v of\n%s", v, tf)
		}
	}
	if v := mainTFValues(strings.Replace(module, "%s", "${local.p}-ci", 1)); v.Project != "" {
		t.Errorf("a template is no literal: %+v", v)
	}
}
