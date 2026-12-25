// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/spend"
	"github.com/jobvm/cli/provider"
	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
)

func fakeSpendTarget(t *testing.T, st provider.StateStore, set gcpdoctor.SpendSettings) {
	t.Helper()
	old := spendTarget
	spendTarget = func(context.Context, common) (provider.StateStore, string, gcpdoctor.SpendSettings, error) {
		return st, "production", set, nil
	}
	t.Cleanup(func() { spendTarget = old })
}

func TestSpendStatusAndResume(t *testing.T) {
	st := &provider.MemState{}
	l := &spend.Ledger{Store: st, Env: "production", TTL: -1}
	now := time.Now()
	if err := l.Add(context.Background(), now, "acme", 9, 1); err != nil {
		t.Fatal(err)
	}
	set := gcpdoctor.SpendSettings{Limits: spend.Limits{DailyUSD: 10, OwnerMonthlyUSD: map[string]float64{"acme": 100}},
		MaxVMs: 20, PushSA: "jobvm-budget@p1.iam.gserviceaccount.com"}
	fakeSpendTarget(t, st, set)

	var out bytes.Buffer
	code, err := run(context.Background(), []string{"spend", "status", "--project", "proj-p1"}, &out)
	if err != nil || code != 0 {
		t.Fatal(code, err)
	}
	for _, want := range []string{"jobvm spend: warning", ": 9.00 USD, limit 10.00 USD", "owner acme: 9.00 USD, limit 100.00 USD",
		"caps: max_vms 20, max_vcpus no limit", "budget stop: on at 100%, not active", "daily spend limit is at 90%"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status has no %q:\n%s", want, out.String())
		}
	}

	// Nothing to resume.
	out.Reset()
	if code, err := run(context.Background(), []string{"spend", "resume", "--project", "proj-p1"}, &out); err != nil || code != 0 ||
		!strings.Contains(out.String(), "not active") {
		t.Fatal(code, err, out.String())
	}

	// A budget stop, then resume.
	n := spend.Notification{BudgetDisplayName: "b", CostAmount: 120, BudgetAmount: 100, CurrencyCode: "USD",
		CostIntervalStart: time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)}
	if out, _, err := l.ApplyBudget(context.Background(), n, 1, now); err != nil || out != spend.BudgetStopped {
		t.Fatal(out, err)
	}
	out.Reset()
	run(context.Background(), []string{"spend", "status", "--project", "proj-p1", "--json"}, &out)
	var s spend.Status
	if err := json.Unmarshal(out.Bytes(), &s); err != nil || s.State != spend.StateStopped || !s.Stop.Stopped {
		t.Fatalf("json status %v %+v\n%s", err, s, out.String())
	}
	out.Reset()
	if code, err := run(context.Background(), []string{"spend", "resume", "--project", "proj-p1", "--by", "ops"}, &out); err != nil || code != 0 ||
		!strings.Contains(out.String(), "The budget stop is off") {
		t.Fatal(code, err, out.String())
	}
	if got, _ := l.GetStop(context.Background(), now); got.Active(now) || got.ResumedBy != "ops" {
		t.Fatalf("stop %+v", got)
	}
	if code, _ := run(context.Background(), []string{"spend", "bogus", "--project", "proj-p1"}, &out); code != 2 {
		t.Fatal(code)
	}
}
