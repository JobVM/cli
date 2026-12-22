// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestModuleSelfContained fails when the Terraform module reads a file
// outside its folder, or when its dashboard set is empty. The module
// moves to its own repository (the release process notes). There a path such as
// "${path.module}/../dashboards" does not exist, and fileset() on a
// missing folder returns an empty set with no error: the install then
// gets no dashboard and nobody sees it.
func TestModuleSelfContained(t *testing.T) {
	needSourceRepo(t)
	files, err := filepath.Glob(filepath.Join(moduleDir, "*.tf"))
	if err != nil {
		t.Fatal(err)
	}
	mods, err := filepath.Glob(filepath.Join(moduleDir, "modules", "*", "*.tf"))
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, mods...)
	if len(files) < 10 {
		t.Fatalf("only %d module files found", len(files))
	}
	// A path that leaves the folder: path.module, then "..".
	up := regexp.MustCompile(`\$\{path\.module\}/\.\.|path\.module\s*,\s*"\.\.`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if up.MatchString(line) {
				t.Errorf("%s:%d reads a path outside the module: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
	dash, err := filepath.Glob(filepath.Join(moduleDir, "dashboards", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dash) == 0 {
		t.Fatal("terraform/dashboards has no *.json: enable_dashboards would create no dashboard (run python3 dashboards/gen.py)")
	}
	mon, err := os.ReadFile(filepath.Join(moduleDir, "monitoring.tf"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mon), `fileset("${path.module}/dashboards", "*.json")`) {
		t.Error("monitoring.tf does not read the dashboards from ${path.module}/dashboards")
	}
}
