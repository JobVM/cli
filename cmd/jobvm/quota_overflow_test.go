// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// jobvm quota plan includes the overflow regions (docs/multi-region.md):
// one table per region and the requests of each region.
func TestQuotaPlanOverflow(t *testing.T) {
	f := newQuotaFake()
	c := "https://compute.googleapis.com/compute/v1/projects/proj-p1"
	f.get[c+"/regions/us-west1"] = map[string]any{"quotas": []any{
		map[string]any{"metric": "N2D_CPUS", "limit": 16, "usage": 0},
		map[string]any{"metric": "INSTANCES", "limit": 32, "usage": 0},
		map[string]any{"metric": "SSD_TOTAL_GB", "limit": 2048, "usage": 0}}}
	withQuotaFake(t, f, "")
	var b bytes.Buffer
	code, err := run(context.Background(), []string{"quota", "plan", "--project", "proj-p1", "--vm-cpus", "4", "--families", "n2d",
		"--overflow-regions", "us-west1"}, &b)
	if code != 0 || err != nil {
		t.Fatalf("code %d err %v\n%s", code, err, b.String())
	}
	out := b.String()
	for _, s := range []string{
		"Overflow region us-west1",
		"N2D vCPUs, us-west1",
		"--quota-id=N2D-CPUS-per-project-region --preferred-value=40 --dimensions=region=us-west1",
		"--dimensions=region=us-central1",
	} {
		if !strings.Contains(out, s) {
			t.Errorf("plan lacks %q\n%s", s, out)
		}
	}
	// The global quota CPUS-ALL-REGIONS is requested once.
	if n := strings.Count(out, "CPUS-ALL-REGIONS: "); n > 1 {
		t.Errorf("CPUS-ALL-REGIONS requested %d times\n%s", n, out)
	}
	b.Reset()
	if code, err := run(context.Background(), []string{"quota", "plan", "--project", "proj-p1", "--families", "n2d",
		"--overflow-regions", "us-west1", "--json"}, &b); code != 0 || err != nil {
		t.Fatal(code, err)
	}
	var doc struct {
		Overflow []struct {
			Region string `json:"region"`
			Quotas []struct {
				QuotaID string `json:"quota_id"`
			} `json:"quotas"`
		} `json:"overflow"`
	}
	if err := json.Unmarshal(b.Bytes(), &doc); err != nil || len(doc.Overflow) != 1 || doc.Overflow[0].Region != "us-west1" || len(doc.Overflow[0].Quotas) == 0 {
		t.Errorf("json: %v %+v\n%s", err, doc, b.String())
	}
	// "none" turns the overflow regions off.
	b.Reset()
	if code, err := run(context.Background(), []string{"quota", "plan", "--project", "proj-p1", "--families", "n2d",
		"--overflow-regions", "none"}, &b); code != 0 || err != nil || strings.Contains(b.String(), "Overflow region") {
		t.Errorf("none: code %d err %v\n%s", code, err, b.String())
	}
}
