// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package poolwire

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// The controller writes the snapshot and the CLI doctor reads it. The
// JSON names and the state key are the stored form, so they must not
// change.
func TestSnapshotJSONNames(t *testing.T) {
	at := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	s := Snapshot{At: at, MinuteUSD: 1, Advice: []Advice{{Key: "type:n2d-standard-8/spot", Enable: true, Mode: "suspend", Size: 2,
		Hours: "Mon-Fri 08-18 UTC", HoursPerWeek: 50, CostUSDMonth: 12.5, ValueUSDMonth: 40, GainP50S: 10, GainP90S: 20,
		JobsPerWeek: 300, Weeks: 4, NoPoolP90S: 41, Measured: true}}}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"at":"2026-11-27T10:00:00Z","advice":[{"key":"type:n2d-standard-8/spot","enable":true,"mode":"suspend","size":2,` +
		`"hours":"Mon-Fri 08-18 UTC","hours_per_week":50,"cost_usd_month":12.5,"value_usd_month":40,"gain_p50_s":10,"gain_p90_s":20,` +
		`"jobs_per_week":300,"weeks":4,"no_pool_p90_s":41,"measured":true}],"minute_usd":1}`
	if string(b) != want {
		t.Errorf("JSON\n got %s\nwant %s", b, want)
	}
	if AdviceKey("") != "pool/production/advice" || AdviceKey("dev") != "pool/dev/advice" {
		t.Errorf("keys %q %q", AdviceKey(""), AdviceKey("dev"))
	}
}

func TestWriteReadAdvice(t *testing.T) {
	ctx := context.Background()
	st := &provider.MemState{}
	if _, ok, err := ReadAdvice(ctx, st, ""); ok || err != nil {
		t.Fatalf("empty store: ok %v err %v", ok, err)
	}
	in := Snapshot{At: time.Unix(1, 0).UTC(), MinuteUSD: 0.5, Advice: []Advice{{Key: "k", Reason: "few jobs"}}}
	if err := WriteAdvice(ctx, st, "", in); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadAdvice(ctx, st, "production")
	if !ok || err != nil || got.Advice[0].Text() != "k: no pool (few jobs)" {
		t.Errorf("read %+v ok %v err %v", got, ok, err)
	}
}
