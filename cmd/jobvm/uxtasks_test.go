// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/consoleapi"
)

// The commands have the same facts as the pages (uxtasks_test.go of the console).
func TestCommandsTellTheLimitFirst(t *testing.T) {
	hold := &consoleapi.Hold{Mode: "paused", Since: time.Date(2026, 12, 25, 9, 30, 0, 0, time.UTC), Who: "Ada", Reason: "new subnet", Resume: "jobvm control set-mode active --reason TEXT"}
	want := "New jobs wait: this install is paused.\nSince 2026-12-25 09:30 UTC, by Ada. Reason: new subnet\nTo start new jobs again: jobvm control set-mode active --reason TEXT\n\n"
	var b strings.Builder
	printJob(&b, common{}, consoleapi.Job{JobID: "1", State: "waiting", Result: "The job has no runner yet: this install is paused", Next: "start new jobs again", Hold: hold})
	if !strings.HasPrefix(b.String(), want+"Job 1: ") || strings.Contains(b.String(), "Next step") {
		t.Errorf("job:\n%s", b.String())
	}
	b.Reset()
	printJobs(&b, common{name: "jobvm"}, consoleapi.Jobs{Hold: hold, Since: "24h"})
	if !strings.HasPrefix(b.String(), want+"Jobs of install") {
		t.Errorf("jobs:\n%s", b.String())
	}

	b.Reset()
	printFleet(&b, common{name: "jobvm"}, consoleapi.Fleet{Install: &consoleapi.FleetLimit{VMs: 6, Max: 10}, Quota: &consoleapi.QuotaFit{Jobs: 8, Limit: "N2D vCPUs, us-central1"}})
	if !strings.HasPrefix(b.String(), "About 8 jobs can run at the same time. Your Google quota for N2D vCPUs, us-central1 is the limit") {
		t.Errorf("fleet:\n%s", b.String())
	}

	b.Reset()
	r := consoleapi.CostReport{By: "repo", NoComparison: &consoleapi.NoComparison{NeedDays: 60, HaveDays: 44, Since: "14d"}, Groups: []consoleapi.CostGroup{{Key: "acme/web"}}}
	r.DataFrom = time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC)
	printCostReport(&b, common{}, r)
	if s := b.String(); !strings.Contains(s, "It needs 60 days of data, and JobVM has 44.") || !strings.Contains(s, "--since 14d") || strings.Contains(s, "not known") || strings.Contains(s, "CHANGE") {
		t.Errorf("cost:\n%s", s)
	}
}
