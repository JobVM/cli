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
	oldEnforce := licenseEnvTarget
	licenseEnvTarget = func(context.Context, common, string) (map[string]string, bool) { return nil, false }
	t.Cleanup(func() { usageTarget, licenseEnvTarget = old, oldEnforce })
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

// listedStore lists the keys of the store and one more key, which the
// read does not find.
type listedStore struct {
	provider.StateStore
	keys []string
}

func (s listedStore) ListKeys(context.Context, string) ([]string, error) { return s.keys, nil }

// jobvm usage tells that a count is incomplete, also in --json.
func TestUsageIncomplete(t *testing.T) {
	month := jobusage.Month(time.Now())
	key := "usage/production/" + month + "/"
	mem := &provider.MemState{}
	if err := mem.Put(t.Context(), key+"00", []byte(`{"jobs":5}`), ""); err != nil {
		t.Fatal(err)
	}
	fakeUsageTarget(t, listedStore{mem, []string{key + "00", key + "01"}}, 0)
	var out bytes.Buffer
	if code, err := run(t.Context(), []string{"usage", "--project", "proj-p1", "--months", "2"}, &out); err != nil || code != 0 {
		t.Fatal(code, err)
	}
	for _, w := range []string{"5 jobs in " + month + " (UTC); no limit set; the count is incomplete for " + month + "\n",
		"1 job count is in the list of the state store, but the read did not find it. Run the command again."} {
		if !strings.Contains(out.String(), w) {
			t.Errorf("no %q in:\n%s", w, out.String())
		}
	}
	out.Reset()
	if code, err := run(t.Context(), []string{"usage", "--project", "proj-p1", "--json"}, &out); err != nil || code != 0 {
		t.Fatal(code, err)
	}
	var r map[string]any
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r["counts_not_found"] != 1.0 {
		t.Errorf("error %v, counts_not_found %v", err, r["counts_not_found"])
	}
}
