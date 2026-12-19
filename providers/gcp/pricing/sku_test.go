// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pricing

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeGetter struct {
	pages map[string]Page
	err   error
}

func (f *fakeGetter) Get(_ context.Context, u string, out any) error {
	if f.err != nil {
		return f.err
	}
	p, ok := f.pages[u]
	if !ok {
		return fmt.Errorf("unexpected url %s", u)
	}
	*(out.(*Page)) = p
	return nil
}

func TestSKUUnitAndPrice(t *testing.T) {
	tests := []struct {
		name      string
		sku       SKU
		wantUnit  string
		wantPrice float64
		wantFree  float64
	}{
		{
			name:      "no pricing info",
			sku:       SKU{SKUID: "empty"},
			wantUnit:  "",
			wantPrice: 0,
			wantFree:  0,
		},
		{
			name: "all free tiers",
			sku: SKU{PricingInfo: []PricingInfo{{PricingExpression: Expression{
				UsageUnit:   "count",
				TieredRates: []Tier{{StartUsageAmount: 0, UnitPrice: Money{Units: "0", Nanos: 0}}},
			}}}},
			wantUnit:  "count",
			wantPrice: 0,
			wantFree:  0,
		},
		{
			name: "free tier followed by paid tier",
			sku: SKU{PricingInfo: []PricingInfo{{PricingExpression: Expression{
				UsageUnit: "count",
				TieredRates: []Tier{
					{StartUsageAmount: 0, UnitPrice: Money{Units: "0"}},
					{StartUsageAmount: 2000000, UnitPrice: Money{Units: "0", Nanos: 400000}},
				},
			}}}},
			wantUnit:  "count",
			wantPrice: 0.0004,
			wantFree:  2000000,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if u := tc.sku.Unit(); u != tc.wantUnit {
				t.Errorf("Unit() = %q, want %q", u, tc.wantUnit)
			}
			p, free := tc.sku.Price()
			if p != tc.wantPrice || free != tc.wantFree {
				t.Errorf("Price() = (%v, %v), want (%v, %v)", p, free, tc.wantPrice, tc.wantFree)
			}
		})
	}
}

func TestFetchReadWritePages(t *testing.T) {
	ctx := context.Background()
	base := CatalogAPI + "services/" + ComputeService + "/skus?pageSize=5000&currencyCode=USD"

	g := &fakeGetter{pages: map[string]Page{
		base:                     {SKUs: []SKU{{SKUID: "s1"}}, NextPageToken: "tok1"},
		base + "&pageToken=tok1": {SKUs: []SKU{{SKUID: "s2"}}},
	}}
	skus, err := Fetch(ctx, g, ComputeService)
	if err != nil || len(skus) != 2 || skus[0].SKUID != "s1" || skus[1].SKUID != "s2" {
		t.Fatalf("Fetch() = %+v, %v", skus, err)
	}

	// API error propagates with service ID.
	if _, err := Fetch(ctx, &fakeGetter{err: errors.New("boom")}, RunService); err == nil || !strings.Contains(err.Error(), RunService) {
		t.Fatalf("Fetch error = %v", err)
	}

	// Loop exceeding MaxPages fails cleanly.
	loopPages := map[string]Page{base: {NextPageToken: "next"}}
	loopPages[base+"&pageToken=next"] = Page{NextPageToken: "next"}
	if _, err := Fetch(ctx, &fakeGetter{pages: loopPages}, ComputeService); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Fatalf("Fetch max pages = %v", err)
	}

	// WritePage and ReadFiles round-trip plus error cases.
	var buf bytes.Buffer
	if err := WritePage(&buf, skus); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	f1 := filepath.Join(dir, "p1.json")
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(f1, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	read, err := ReadFiles(f1)
	if err != nil || len(read) != 2 {
		t.Fatalf("ReadFiles() = %+v, %v", read, err)
	}
	if _, err := ReadFiles(filepath.Join(dir, "missing.json")); err == nil {
		t.Fatal("ReadFiles missing succeeded")
	}
	if _, err := ReadFiles(bad); err == nil {
		t.Fatal("ReadFiles bad JSON succeeded")
	}
}

func TestFillFromAndCompareBranches(t *testing.T) {
	b := NewBook()
	b.Families["us-central1"] = map[string]Rate{"n2": {CPU: 0.03, GB: 0.004}}
	b.Types["us-central1"] = map[string]Pair{"g2-standard-4": {OnDemand: 0.7}}

	old := Old{
		Rates: map[string]map[string][4]float64{
			"us-central1": {
				"n2":      {0.03, 0.004, 0.01, 0.001},
				"c3":      {0.04, 0.005, 0.012, 0.0015},
				"ignored": {1, 1, 1, 1},
			},
		},
		Types: map[string]map[string][2]float64{
			"us-central1": {
				"g2-standard-4": {0.7, 0.25},
				"g2-standard-8": {1.4, 0.5},
			},
		},
	}
	b.FillFrom(old, []string{"n2", "c3"})
	if b.Families["us-central1"]["n2"].SpotCPU != 0.01 || b.Families["us-central1"]["c3"].CPU != 0.04 {
		t.Fatalf("FillFrom families = %+v", b.Families["us-central1"])
	}
	if b.Types["us-central1"]["g2-standard-4"].Spot != 0.25 || b.Types["us-central1"]["g2-standard-8"].OnDemand != 1.4 {
		t.Fatalf("FillFrom types = %+v", b.Types["us-central1"])
	}

	// Compare when an item is missing in the book and Pct() on zero/non-zero Old.
	delete(b.Types["us-central1"], "g2-standard-8")
	diffs, _ := Compare(b, old, []string{"n2", "c3", "ignored"}, 0.005)
	if len(diffs) == 0 {
		t.Fatal("Compare expected missing diffs")
	}
	if got := (Diff{Old: 0, New: 1}).Pct(); got != 100 {
		t.Errorf("Pct(0->1) = %v, want 100", got)
	}
	if got := (Diff{Old: 2, New: 3}).Pct(); got != 50 {
		t.Errorf("Pct(2->3) = %v, want 50", got)
	}
}
