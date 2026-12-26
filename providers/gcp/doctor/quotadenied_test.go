// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
)

// TestDeniedQuotaRequest: Google denied 64 vCPUs. The plan never asks for 64 or
// more again: it names the request and another way. A smaller value is a new
// question.
func TestDeniedQuotaRequest(t *testing.T) {
	const n2d = "N2D-CPUS us-central1"
	asks := func(rep *QuotaReport) bool {
		for _, q := range rep.Requests() {
			if q.Key.String() == n2d {
				return true
			}
		}
		return false
	}
	rep := quotaReport(t, quotaFake(), QuotaConfig{Region: "us-central1", PeakJobs: 20, CPU: 4}) // needs 80
	if asks(rep) {
		t.Error("the plan sends the denied request again")
	}
	ds := rep.Denied()
	if len(ds) != 1 || ds[0].Pref.Key().String() != n2d || ds[0].Need < 80 || len(ds[0].Instead) != 3 || !strings.Contains(ds[0].Instead[0], "another machine family") {
		t.Fatalf("%+v", ds)
	}
	if got, want := ds[0].Text(), "Google denied your request for 64. The limit stays 16."; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	r := QuotaResult(rep, "p1", "us-central1", now)
	if s := strings.Join(r.Details, "\n") + r.Fix; !strings.Contains(s, "Google denied the request") || strings.Contains(s, "again for the quota") {
		t.Errorf("%s", s)
	}
	if rep = quotaReport(t, quotaFake(), QuotaConfig{Region: "us-central1", PeakJobs: 10, CPU: 4}); !asks(rep) { // needs 40
		t.Error("no request for a smaller value")
	}
}
