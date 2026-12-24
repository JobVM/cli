// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package cost

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestEstimate(t *testing.T) {
	r := Rate{VMHour: 0.36, DiskGBHour: 0.0001, DiskGB: 100} // 0.37 per hour
	if got := Estimate(r, 1800); !near(got, 0.185) {
		t.Errorf("30 min: %v", got)
	}
	if got := Estimate(r, 10); !near(got, 0.37/60) {
		t.Errorf("minimum 1 min: %v", got)
	}
	if Estimate(Rate{}, 100) != 0 || Estimate(r, 0) != 0 {
		t.Error("unknown price or no time must give 0")
	}
}

func TestGitHubPerMinute(t *testing.T) {
	for _, tc := range []struct {
		arch string
		cpu  int
		gpu  bool
		want float64
		ok   bool
	}{
		{"x64", 1, false, 0.002, true},
		{"x64", 2, false, 0.006, true},
		{"x64", 4, false, 0.012, true},
		{"x64", 6, false, 0.022, true}, // the next size up: 8 cores
		{"x64", 96, false, 0.252, true},
		{"x64", 128, false, 0, false},
		{"arm64", 1, false, 0.005, true},
		{"arm64", 4, false, 0.008, true},
		{"arm64", 64, false, 0.098, true},
		{"arm64", 72, false, 0, false},
		{"x64", 4, true, 0.052, true},
		{"x64", 8, true, 0, false},
		{"", 0, false, 0.006, true},
		{"riscv", 2, false, 0, false},
	} {
		got, ok := GitHubPerMinute(tc.arch, tc.cpu, tc.gpu)
		if ok != tc.ok || !near(got, tc.want) {
			t.Errorf("%s %d gpu=%v: %v %v, want %v %v", tc.arch, tc.cpu, tc.gpu, got, ok, tc.want, tc.ok)
		}
	}
}

func TestRecordAndLogLineRoundTrip(t *testing.T) {
	created := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	j := Job{JobID: 42, VM: "jobvm-42", Repo: "acme/web", Workflow: "ci", MachineType: "n2d-standard-4",
		Family: "n2d", Region: "us-central1", Arch: "x64", CPU: 4, Spot: true,
		Rate:    Rate{VMHour: 0.04, DiskGBHour: 0.000136986, DiskGB: 75},
		Created: created, Deleted: created.Add(10*time.Minute + 30*time.Second), JobSeconds: 8*60 + 1}
	rec := j.Record()
	if rec.Seconds != 630 || rec.Job != "42" || !rec.Spot {
		t.Errorf("record %+v", rec)
	}
	wantUSD := (0.04 + 0.000136986*75) * 630 / 3600
	if !near(rec.USD, wantUSD) {
		t.Errorf("usd %v, want %v", rec.USD, wantUSD)
	}
	// GitHub bills the job time, rounded up: 8 min 1 s is 9 minutes at 0.012.
	if rec.GitHubMinutes != 9 || !near(rec.GitHubUSD, 0.108) {
		t.Errorf("github %v min %v usd", rec.GitHubMinutes, rec.GitHubUSD)
	}

	// The log line as the controller writes it (slog JSON, Cloud Logging keys).
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.MessageKey {
			a.Key = "message"
		}
		return a
	}}))
	log.Info(LogMessage, LogArgs(rec, j.Rate.Hourly())...)
	var fields map[string]any
	if err := json.Unmarshal(buf.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	got, ok := FromFields(rec.Time, fields)
	if !ok {
		t.Fatalf("not a cost line: %s", buf.String())
	}
	if got.Job != "42" || got.Repo != "acme/web" || got.Workflow != "ci" || got.MachineType != "n2d-standard-4" ||
		!got.Spot || got.Seconds != 630 || !near(got.USD, math.Round(wantUSD*1e6)/1e6) || got.GitHubMinutes != 9 {
		t.Errorf("parsed %+v", got)
	}
	if _, ok := FromFields(rec.Time, map[string]any{"message": "vm created", "usd": 1.0}); ok {
		t.Error("other message parsed as a cost line")
	}
	if _, ok := FromFields(rec.Time, map[string]any{"message": LogMessage}); ok {
		t.Error("line without usd parsed")
	}
	// Strings from another log store parse too.
	r2, ok := FromFields(rec.Time, map[string]any{"msg": LogMessage, "usd": "0.5", "spot": "true", "job": 7.0})
	if !ok || r2.USD != 0.5 || !r2.Spot || r2.Job != "7" {
		t.Errorf("string fields: %+v", r2)
	}
}

func TestNoGitHubEquivalent(t *testing.T) {
	c := time.Now()
	rec := Job{Arch: "x64", CPU: 180, Rate: Rate{VMHour: 5}, Created: c, Deleted: c.Add(time.Hour)}.Record()
	if rec.GitHubUSD != 0 || rec.GitHubMinutes != 0 || rec.USD != 5 {
		t.Errorf("%+v", rec)
	}
}

func recs() []provider.CostRecord {
	d1 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	d2 := d1.Add(24 * time.Hour)
	return []provider.CostRecord{
		{Time: d1, Repo: "acme/web", Workflow: "ci", Seconds: 3600, USD: 0.10, GitHubUSD: 0.72},
		{Time: d1, Repo: "acme/web", Workflow: "release", Seconds: 1800, USD: 0.30, GitHubUSD: 0.36},
		{Time: d2, Repo: "Acme/API.Server", Workflow: "ci", Seconds: 600, USD: 0.05, GitHubUSD: 0},
	}
}

func TestBuildReport(t *testing.T) {
	since := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
	until := since.Add(7 * 24 * time.Hour)
	rep, err := Build(recs(), nil, ByRepo, "", since, until)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total.Jobs != 3 || !near(rep.Total.USD, 0.45) || !near(rep.Total.GitHubUSD, 1.08) || !near(rep.Total.SavingUSD, 0.63) {
		t.Errorf("total %+v", rep.Total)
	}
	if len(rep.Rows) != 2 || rep.Rows[0].Key != "acme/web" || rep.Rows[1].Key != "acme/api_server" || rep.NoEquivalent != 1 {
		t.Errorf("rows %+v", rep.Rows)
	}
	rep, _ = Build(recs(), nil, ByWorkflow, "acme/WEB", since, until)
	if len(rep.Rows) != 2 || rep.Rows[0].Key != "acme/web release" || rep.Total.Jobs != 2 {
		t.Errorf("by workflow %+v", rep.Rows)
	}
	rep, _ = Build(recs(), nil, ByDay, "", since, until)
	if len(rep.Rows) != 2 || rep.Rows[0].Key != "2026-11-20" || rep.Rows[0].Jobs != 2 {
		t.Errorf("by day %+v", rep.Rows)
	}
	if _, err := Build(nil, nil, "zone", "", since, until); err == nil {
		t.Error("bad --by accepted")
	}
}

func TestBuildWithBilling(t *testing.T) {
	since := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
	bill := []provider.BillingRow{
		{Day: "2026-11-20", Repo: "acme/web", Workflow: "ci", USD: 0.08, Currency: "USD"},
		{Day: "2026-11-20", Repo: "acme/web", Workflow: "release", USD: 0.25, Currency: "USD"},
		{Day: "2026-11-21", Repo: "acme/api_server", Workflow: "ci", USD: 0.04, Currency: "USD"},
	}
	rep, _ := Build(recs(), bill, ByRepo, "", since, since.Add(7*24*time.Hour))
	if rep.Total.BillingUSD == nil || !near(*rep.Total.BillingUSD, 0.37) {
		t.Fatalf("billing total %+v", rep.Total)
	}
	for _, r := range rep.Rows {
		if r.BillingUSD == nil {
			t.Errorf("row %s has no billing value (keys do not match)", r.Key)
		}
	}
	var buf bytes.Buffer
	rep.WriteText(&buf)
	if !strings.Contains(buf.String(), "billing USD") || !strings.Contains(buf.String(), "0.37") {
		t.Errorf("text:\n%s", buf.String())
	}
}

func TestReportNoData(t *testing.T) {
	since := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	rep, err := Build(nil, nil, "", "", since, since.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := rep.WriteText(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "note: no cost lines") || !strings.Contains(out, "total") || strings.Contains(out, "saving,") || strings.Contains(out, "in the estimate") {
		t.Errorf("text:\n%s", out)
	}
	buf.Reset()
	rep.WriteJSON(&buf)
	var back Report
	if err := json.Unmarshal(buf.Bytes(), &back); err != nil || back.Total.Jobs != 0 || back.Note == "" {
		t.Errorf("json %s %v", buf.String(), err)
	}
}

func TestParseSince(t *testing.T) {
	for in, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "1d": 24 * time.Hour, "3650d": 3650 * 24 * time.Hour, "36h": 36 * time.Hour, "90m": 90 * time.Minute} {
		if got, err := ParseSince(in); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "0d", "-1d", "1.5d", "abc", "-2h", "-7d", "200000d", "3651d", "87601h", "99999999999999999999d"} {
		if _, err := ParseSince(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

// TestReportScope: the report tells which part of the bill is in the
// saving and which part is not, as text and as JSON. The old
// text "saving: 88%" did not tell that it has only VMs and boot disks.
func TestReportScope(t *testing.T) {
	now := time.Now()
	recs := []provider.CostRecord{{Time: now, Repo: "acme/web", Seconds: 600, USD: 0.012, GitHubUSD: 0.1}}
	rep, err := Build(recs, []provider.BillingRow{}, ByRepo, "", now.Add(-time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := rep.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"saving, VMs and boot disks only: 88%", "\nin the estimate: the runner VMs", "\nnot in the estimate: external IPs",
		"the shared part of the install", "the saving on your bill is lower", "\nbilling column: "} {
		if !strings.Contains(b.String(), s) {
			t.Errorf("no %q in:\n%s", s, b.String())
		}
	}
	b.Reset()
	if err := rep.WriteJSON(&b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `"not_in_estimate": [`) || !strings.Contains(b.String(), `"in_estimate": [`) {
		t.Errorf("JSON:\n%s", b.String())
	}
}
