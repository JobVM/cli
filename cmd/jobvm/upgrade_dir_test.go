// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// jobvm upgrade changes the main.tf of --dir, so it reads the install of
// that main.tf: a missing flag takes its value, and another value stops.
func TestUpgradeInstallOfDir(t *testing.T) {
	dir := t.TempDir()
	main := "module \"jobvm\" {\n  project_id = \"acme-ci-123\"\n  region = \"europe-west4\"\n  name = \"ci-test\"\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JOBVM_PROJECT", "acme-other-1") // not a flag: main.tf wins
	o, err := parseUpgrade([]string{"--to", "0.3.0", "--dir", dir}, io.Discard)
	if err != nil || o.c.project != "acme-ci-123" || o.c.region != "europe-west4" || o.c.name != "ci-test" {
		t.Errorf("%v %+v", err, o.c)
	}
	for _, f := range [][]string{{"--name", "jobvm"}, {"--region", "us-central1"}, {"--project", "acme-prod-1"}} {
		_, err := parseUpgrade(append([]string{"--to", "0.3.0", "--dir", dir}, f...), io.Discard)
		if err == nil || !strings.Contains(err.Error(), f[0]+" "+f[1]) || !strings.Contains(err.Error(), "main.tf") {
			t.Errorf("%v: %v", f, err)
		}
	}
	if _, err := parseUpgrade([]string{"--to", "0.3.0", "--dir", dir, "--name", "ci-test"}, io.Discard); err != nil {
		t.Error(err)
	}
}

// upgrade --dir with name = var.name reads the install "jobvm".
func TestUpgradeNameExpression(t *testing.T) {
	dir := t.TempDir()
	main := "module \"jobvm\" {\n  project_id = \"acme-ci-123\"\n  region = var.region\n  name = var.name\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(main), 0o644); err != nil {
		t.Fatal(err)
	}
	o, err := parseUpgrade([]string{"--to", "0.3.0", "--dir", dir}, io.Discard)
	if err == nil {
		t.Errorf("no error: it reads the install %q in %q and writes in this main.tf", o.c.name, o.c.region)
	}
	if err != nil && (!strings.Contains(err.Error(), "region with an expression") || !strings.Contains(err.Error(), "--region")) {
		t.Error(err)
	}
	// The flags tell the install.
	o, err = parseUpgrade([]string{"--to", "0.3.0", "--dir", dir, "--name", "ci", "--region", "europe-west4"}, io.Discard)
	if err != nil || o.c.name != "ci" || o.c.region != "europe-west4" || o.c.project != "acme-ci-123" {
		t.Errorf("%v %+v", err, o.c)
	}
}
