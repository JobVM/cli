// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	jobusage "github.com/jobvm/cli/internal/usage"
	"github.com/jobvm/cli/provider"
)

func fakeUsageTarget(t *testing.T, st provider.StateStore, limit int64) {
	t.Helper()
	old := usageTarget
	usageTarget = func(context.Context, common, string) (provider.StateStore, string, int64, error) {
		return st, "production", limit, nil
	}
	oldEnforce := licenseEnforceTarget
	licenseEnforceTarget = func(context.Context, common, string) (string, bool) { return "", false }
	t.Cleanup(func() { usageTarget, licenseEnforceTarget = old, oldEnforce })
}

func TestUsageCommand(t *testing.T) {
	st := &provider.MemState{}
	c := &jobusage.Counter{Store: st, Env: "production", TTL: -1}
	now := time.Now()
	for i := range 9 {
		if _, err := c.Count(context.Background(), now, fmt.Sprintf("j%d", i), jobusage.KindVM); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.Count(context.Background(), now, "rjobvm-ss-1", jobusage.KindPool); err != nil {
		t.Fatal(err)
	}
	fakeUsageTarget(t, st, 12)

	var out bytes.Buffer
	code, err := run(context.Background(), []string{"usage", "--project", "proj-p1", "--months", "3"}, &out)
	if err != nil || code != 0 {
		t.Fatal(code, err, out.String())
	}
	month := jobusage.Month(now)
	for _, want := range []string{
		"jobvm usage: 10 of 12 jobs in " + month + " (UTC): 83.3% of the limit",
		"80% of the limit is reached. Jobs still run",
		"MONTH",
		"tier: up to 50,000 jobs per month", "next tier: up to 200,000 jobs per month",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	row := ""
	for _, l := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(l); len(f) > 0 && f[0] == month {
			row = strings.Join(f, " ")
		}
	}
	if row != month+" 10 9 1 0 0" {
		t.Errorf("row %q", row)
	}
	n := 0
	for _, l := range strings.Split(out.String(), "\n") {
		if f := strings.Fields(l); len(f) == 6 && strings.HasPrefix(f[0], "20") {
			n++
		}
	}
	if n != 3 {
		t.Errorf("%d month rows, want 3:\n%s", n, out.String())
	}

	out.Reset()
	if code, err := run(context.Background(), []string{"usage", "--project", "proj-p1", "--json"}, &out); err != nil || code != 0 {
		t.Fatal(code, err)
	}
	var r jobusage.Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err, out.String())
	}
	if r.Jobs != 10 || r.Limit != 12 || r.Level != jobusage.LevelWarning || len(r.Months) != 13 || r.Months[0].Kinds["pool"] != 1 {
		t.Fatalf("json %+v", r)
	}

	if code, _ := run(context.Background(), []string{"usage", "--project", "proj-p1", "--months", "0"}, &out); code != 2 {
		t.Errorf("--months 0: code %d", code)
	}
}
