// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// --max-vcpus is the module variable max_vcpus, in both commands.
func TestMaxVCPUsFlag(t *testing.T) {
	setVersion(t, "0.2.0")
	installFakes(t, "")
	dir := t.TempDir()
	d, code, _, _ := runInstallJSON(t, installArgs(dir, "--yes", "--json", "--max-vcpus", "16")...)
	if code != exitApproval || d.Settings == nil || d.Settings.MaxVCPUs == nil || *d.Settings.MaxVCPUs != 16 {
		t.Fatalf("exit %d, %+v", code, d)
	}
	if !strings.Contains(d.ApproveCommand, " --max-vcpus 16 ") {
		t.Errorf("approve_command %q", d.ApproveCommand)
	}
	if a := tfAttrOf(moduleBlock(readMain(t, dir)), "max_vcpus"); a.Value != "16" {
		t.Errorf("max_vcpus %+v in:\n%s", a, readMain(t, dir))
	}
	// Another value stops; no flag keeps main.tf.
	if code, _, err := installWith(t, dir, "--max-vcpus", "32"); code != 2 || err == nil || !strings.Contains(err.Error(), "set max_vcpus = 32 in main.tf") {
		t.Errorf("%d %v", code, err)
	}
	if d, code, _, _ := runInstallJSON(t, installArgs(dir, "--yes", "--json")...); code != exitApproval || *d.Settings.MaxVCPUs != 16 {
		t.Errorf("exit %d, %+v", code, d.Settings)
	}
	if code, _, err := installWith(t, t.TempDir(), "--max-vcpus", "-1"); code != 2 || err == nil || !strings.Contains(err.Error(), "--max-vcpus") {
		t.Errorf("%d %v", code, err)
	}
	// No flag: no line, and no cap in the JSON.
	d, _, _, _ = runInstallJSON(t, installArgs(t.TempDir(), "--yes", "--json")...)
	if d.Settings == nil || d.Settings.MaxVCPUs == nil || *d.Settings.MaxVCPUs != 0 {
		t.Errorf("%+v", d.Settings)
	}
	// jobvm init --production: one line, not the "# max_vcpus" line too.
	dir = t.TempDir()
	var out bytes.Buffer
	if code, err := run(context.Background(), initArgs(dir, "--no-doctor", "--production", "--max-vcpus", "16"), &out); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	if n := strings.Count(readMain(t, dir), "max_vcpus"); n != 1 {
		t.Errorf("%d max_vcpus in:\n%s", n, readMain(t, dir))
	}
}
