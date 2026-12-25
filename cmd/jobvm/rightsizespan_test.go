// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/internal/events"
)

// TestRightsizeShortSince: an install with 14 days of data, 40 jobs a day
// of 1 h, 0.04 USD less for each hour. One day of it has 48 USD in 30 days,
// also when the read of this day stops at its limit.
func TestRightsizeShortSince(t *testing.T) {
	old, oldP := eventSource, rightsizePrices
	t.Cleanup(func() { eventSource, rightsizePrices = old, oldP })
	rightsizePrices = func(_, mt string) (float64, float64) {
		return map[string]float64{"n2d-standard-8": 0.40, "n2d-standard-4": 0.20}[mt], map[string]float64{"n2d-standard-8": 0.08, "n2d-standard-4": 0.04}[mt]
	}
	// At noon the last 24 hours have jobs on 2 UTC days, which a suggestion needs.
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	oldNow := rightsizeNow
	rightsizeNow = func() time.Time { return now }
	t.Cleanup(func() { rightsizeNow = oldNow })
	eventSource = func(_ context.Context, _ common, since time.Time, event string, max int, _ ...string) ([]events.Record, error) {
		var rs []events.Record
		for i := range 14 * 40 {
			r := events.Record{Time: now.Add(-time.Duration(i)*36*time.Minute - 18*time.Minute), Event: event, Reason: "sampled", Repo: "acme/web", Workflow: "ci", JobName: "build",
				Machine: "n2d-standard-8", Zone: "us-central1-a", Spot: "true",
				Details: map[string]any{"vcpus": 8.0, "mem_total_mb": 32768.0, "cpu_p95_pm": 200.0, "mem_max_mb": 6144.0, "job_ms": 3_600_000.0}}
			if !r.Time.Before(since) && len(rs) < max {
				rs = append(rs, r)
			}
		}
		return rs, nil
	}
	for _, args := range [][]string{{"--since", "14d"}, {"--since", "3d"}, {"--since", "1d"}, {"--since", "1d", "--max", "40"}, {"--since", "14d", "--max", "200"}} {
		var out bytes.Buffer
		if _, err := rightsizeCmd(context.Background(), append(args, "--project", "proj-p1", "--json"), &out); err != nil {
			t.Fatal(err)
		}
		var rep struct {
			Save float64 `json:"save_usd_month"`
		}
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		if math.Abs(rep.Save-48) > 1.3 {
			t.Errorf("%v: %.2f USD, want 48", args, rep.Save)
		}
		out.Reset()
		if _, err := rightsizeCmd(context.Background(), append(args, "--project", "proj-p1"), &out); err != nil {
			t.Fatal(err)
		}
		if note := strings.Contains(out.String(), "is an estimate from"); note != (args[1] != "14d" || len(args) > 2) {
			t.Errorf("%v: note %v:\n%s", args, note, out.String())
		}
	}
}
