// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/firstjob"
)

// TestFirstWorkflowInREADME: the README shows the workflow of the link.
func TestFirstWorkflowInREADME(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	want := ""
	for _, l := range strings.Split(strings.TrimSuffix(firstjob.Workflow(""), "\n"), "\n") {
		want += "   " + l + "\n"
	}
	if !strings.Contains(string(b), want) {
		t.Errorf("README.md has not this workflow:\n%s", want)
	}
}
