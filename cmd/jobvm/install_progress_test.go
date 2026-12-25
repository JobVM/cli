// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	core "github.com/jobvm/cli/internal/doctor"
	"github.com/jobvm/cli/provider"
)

type slowApply struct{ lines []string }

func (s slowApply) Run(_ context.Context, _ string, _ []string, stdout, stderr io.Writer, _ string, _ ...string) (int, error) {
	for _, l := range s.lines {
		// A line can come in two writes.
		fmt.Fprint(stdout, l[:len(l)/2])
		fmt.Fprint(stdout, l[len(l)/2:]+"\n")
	}
	fmt.Fprintln(stderr, "a warning")
	return 0, nil
}

func TestApplyProgress(t *testing.T) {
	old := applyEvery
	t.Cleanup(func() { applyEvery = old })
	var out bytes.Buffer
	r := slowApply{[]string{
		"module.jobvm.google_a.b: Creating...",
		"module.jobvm.google_a.b: Still creating... [10s elapsed]",
		"module.jobvm.google_a.b: Creation complete after 12s [id=value-not-printed]",
		"module.jobvm.google_a.c: Modifications complete after 1s [id=value-not-printed]",
		"module.jobvm.google_a.d: Destruction complete after 0s",
		"module.jobvm.google_a.d: Creation complete after 0s [id=value-not-printed]",
		"Apply complete! Resources: 2 added, 1 changed, 1 destroyed.",
	}}
	i := &installer{o: &initOpts{IaC: "tofu"}, out: &out, run: r, planned: &planSummary{Add: 1, Change: 1, Replace: 1}}
	applyEvery = 0
	code, all, err := i.applyTool(context.Background(), "apply")
	if err != nil || code != 0 || !strings.Contains(all, "Apply complete!") || !strings.Contains(all, "a warning") {
		t.Fatalf("code %d, err %v, output:\n%s", code, err, all)
	}
	if !strings.Contains(out.String(), "  4 of 4 resources done (") || strings.Contains(out.String(), "value-not-printed") {
		t.Errorf("progress:\n%s", out.String())
	}
	// A short apply prints no progress line.
	out.Reset()
	applyEvery = old
	if _, _, err := i.applyTool(context.Background(), "apply"); err != nil || out.Len() != 0 {
		t.Errorf("err %v, output %q", err, out.String())
	}
}

func TestWaitsFor(t *testing.T) {
	d := core.Doc{Checks: []core.Report{
		{ID: "gcp.run", Title: "Controller service", Result: provider.Result{Status: provider.Fail}},
		{ID: "gcp.api", Title: "APIs", Result: provider.Result{Status: provider.Pass}},
		{ID: "gcp.x", Result: provider.Result{Status: provider.Fail}},
	}}
	if got := waitsFor(d); got != "Controller service (gcp.run), gcp.x" {
		t.Error(got)
	}
}
