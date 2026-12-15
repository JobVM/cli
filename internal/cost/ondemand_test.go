// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cost

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"math"
	"testing"
	"time"
)

// on_demand_usd: the same VM life at the on-demand price. A spot VM with
// no on-demand price has 0 (not known); an on-demand VM uses its price.
func TestRecordOnDemandUSD(t *testing.T) {
	created := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	j := Job{JobID: 1, Spot: true, Arch: "x64", CPU: 4,
		Rate:    Rate{VMHour: 0.04, OnDemandVMHour: 0.16, DiskGBHour: 0.0001, DiskGB: 100},
		Created: created, Deleted: created.Add(30 * time.Minute)}
	rec := j.Record()
	if want := (0.16 + 0.01) / 2; !near(rec.OnDemandUSD, want) {
		t.Errorf("spot on_demand_usd %v, want %v", rec.OnDemandUSD, want)
	}
	j.Rate.OnDemandVMHour = 0
	if rec := j.Record(); rec.OnDemandUSD != 0 {
		t.Errorf("spot with no on-demand price: %v", rec.OnDemandUSD)
	}
	j.Spot = false
	j.Rate.VMHour = 0.16
	if rec := j.Record(); !near(rec.OnDemandUSD, rec.USD) {
		t.Errorf("on-demand VM: %v, usd %v", rec.OnDemandUSD, rec.USD)
	}
	// A power-off before the delete: the VM part ends at the power-off.
	j = Job{Spot: true, Workflow: "ci_build", WorkflowName: "CI build", Rate: Rate{VMHour: 0.04, OnDemandVMHour: 0.16, DiskGBHour: 0.0001, DiskGB: 100},
		Created: created, Stopped: created.Add(10 * time.Minute), Deleted: created.Add(30 * time.Minute)}
	rec = j.Record()
	if want := 0.16/6 + 0.01/2; !near(rec.OnDemandUSD, want) {
		t.Errorf("powered off: %v, want %v", rec.OnDemandUSD, want)
	}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info(LogMessage, LogArgs(rec, j.Rate.Hourly())...)
	var fields map[string]any
	if err := json.Unmarshal(buf.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if got, ok := FromFields(rec.Time, fields); !ok || math.Abs(got.OnDemandUSD-rec.OnDemandUSD) > 1e-6 || got.WorkflowName != "CI build" || got.Workflow != "ci_build" {
		t.Errorf("parsed %+v", got)
	}
}
