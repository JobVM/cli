// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/spend"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

// The commands that the CLI prints as next steps name the install. On a
// second install, a command without --name acts on the install "jobvm".
func TestNextCommandsNameTheInstall(t *testing.T) {
	ctx := context.Background()
	st := &provider.MemState{}
	fakeControlTarget(t, st)
	fakeSpendTarget(t, st, gcpdoctor.SpendSettings{})
	second := []string{"--project", "proj-p1", "--region", "europe-west4", "--name", "ci-two"}
	const flags = " --project proj-p1 --region europe-west4 --name ci-two"
	runOut := func(want string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		if _, err := run(ctx, args, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("%v: no %q in:\n%s", args[:2], want, out.String())
		}
	}
	back := "jobvm control set-mode active" + flags + " --reason TEXT"
	runOut(back, append([]string{"control", "set-mode", "paused", "--reason", "x"}, second...)...)
	runOut(back, append([]string{"control", "status"}, second...)...)
	// The region is a default that the user did not give, the name is a
	// default that the user gave.
	runOut("set-mode active --project proj-p1 --name jobvm --reason", "control", "status", "--project", "proj-p1", "--name", "jobvm")

	now := time.Now()
	l := &spend.Ledger{Store: st, Env: "production", TTL: -1}
	n := spend.Notification{BudgetDisplayName: "b", CostAmount: 120, BudgetAmount: 100, CurrencyCode: "USD",
		CostIntervalStart: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)}
	if _, _, err := l.ApplyBudget(ctx, n, 1, now); err != nil {
		t.Fatal(err)
	}
	runOut("jobvm spend resume"+flags, append([]string{"spend", "status"}, second...)...)
	runOut("jobvm spend status"+flags, append([]string{"control", "status"}, second...)...)

	// jobvm logs: the next step of a job that waits.
	f := newFakeAPI()
	f.get["https://compute.googleapis.com/compute/v1/projects/test-proj/aggregated/instances"] = map[string]any{"items": map[string]any{}}
	f.logs["jsonPayload.job=99"] = []map[string]any{{"timestamp": "2026-12-22T09:55:00Z", "severity": "INFO", "jsonPayload": map[string]any{
		"message": "event launch.skip", "jobvm_event": 1, "event": "launch.skip", "reason": "held", "job_id": "99", "details": map[string]any{"mode": "paused"}}}}
	var out bytes.Buffer
	if err := printLogs(ctx, f, common{project: "test-proj", region: "europe-west4", name: "ci-two"}, "99", false, time.Hour, &out, now); err != nil {
		t.Fatal(err)
	}
	if want := "next step: read who did it (jobvm control status --project test-proj --region europe-west4 --name ci-two)"; !strings.Contains(out.String(), want) {
		t.Errorf("no %q in:\n%s", want, out.String())
	}
}
