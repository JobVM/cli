// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cost

// Tests of the record of a VM that powered off before its delete (GCE
// regression of dev196, 2026-12-04, observation 3). GCE does not bill the
// vCPU and memory of a TERMINATED VM, only its disks. Thus the VM part of
// the estimate ends at the power-off, and the disk part ends at the
// delete.

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"
	"time"
)

func TestPoweredOffRecord(t *testing.T) {
	c := time.Date(2026, 12, 4, 21, 22, 0, 0, time.UTC)
	rate := Rate{VMHour: 0.06, DiskGBHour: 0.0001, DiskGB: 10}
	j := Job{JobID: 7, VM: "jobvm-7", Arch: "x64", CPU: 2, Rate: rate,
		Created: c, Deleted: c.Add(600 * time.Second), Stopped: c.Add(90 * time.Second)}
	rec := j.Record()
	// The VM part: 90 s at 0.06 USD/h. The disk part: 600 s at 0.001 USD/h.
	want := 0.06*90/3600 + 0.001*600/3600
	if !near(rec.USD, want) {
		t.Errorf("usd %v; want %v (the VM part to the power-off, the disk part to the delete)", rec.USD, want)
	}
	if rec.Seconds != 600 || rec.RunSeconds != 90 {
		t.Errorf("seconds %v, run_seconds %v; want 600 and 90", rec.Seconds, rec.RunSeconds)
	}
	// With no job time, the GitHub-hosted minutes are the run time.
	if rec.GitHubMinutes != 2 {
		t.Errorf("github_minutes %v; want 2 (the run time, 90 s)", rec.GitHubMinutes)
	}
	// The minimum billed time applies to each part.
	j.Stopped = c.Add(10 * time.Second)
	if r := j.Record(); !near(r.USD, 0.06*60/3600+0.001*600/3600) {
		t.Errorf("usd %v; want the 60 s minimum for the VM part", r.USD)
	}
	// A stop time out of the life does not count: the record is as before.
	for _, st := range []time.Time{{}, c.Add(-time.Second), c, c.Add(600 * time.Second), c.Add(700 * time.Second)} {
		j.Stopped = st
		r := j.Record()
		if !near(r.USD, Estimate(rate, 600)) || r.RunSeconds != 0 || r.GitHubMinutes != 10 {
			t.Errorf("stopped %v: record %+v; want the full life", st, r)
		}
	}
	// run_seconds survives the log line.
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info(LogMessage, LogArgs(rec, rate.Hourly())...)
	var fields map[string]any
	if err := json.Unmarshal(buf.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if got, ok := FromFields(rec.Time, fields); !ok || got.RunSeconds != 90 {
		t.Errorf("parsed %+v %v; want run_seconds 90", got, ok)
	}
}
