// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pricing

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// fakeBQ answers like the BigQuery jobs.query and getQueryResults methods:
// the first answer is "not complete", then two pages of rows. The rows
// are made by hand: the test has no real pricing export.
type fakeBQ struct {
	posts []map[string]any
	gets  []string
}

func row(vals ...string) map[string]any {
	var f []map[string]any
	for _, v := range vals {
		f = append(f, map[string]any{"v": v})
	}
	return map[string]any{"f": f}
}

func (f *fakeBQ) Post(_ context.Context, url string, in, out any) error {
	f.posts = append(f.posts, in.(map[string]any))
	return remarshal(map[string]any{"jobComplete": false,
		"jobReference": map[string]any{"projectId": "p", "jobId": "j1", "location": "US"}}, out)
}

func (f *fakeBQ) Get(_ context.Context, url string, out any) error {
	f.gets = append(f.gets, url)
	if !strings.Contains(url, "pageToken=") {
		return remarshal(map[string]any{"jobComplete": true, "pageToken": "t2", "rows": []any{
			// n2d vCPU: 30% discount, price for 1 unit.
			row("A03E-E620-7389", "2026-11-22T06:00:00Z", `[{"start":0,"usd":0.0192514,"qty":1}]`),
			// Spot n2d vCPU: the export gives a price per 100 units.
			row("0434-AD25-7163", "2026-11-22T06:00:00Z", `[{"start":0,"usd":1.39,"qty":100}]`),
		}}, out)
	}
	return remarshal(map[string]any{"jobComplete": true, "rows": []any{
		// Cloud Run request-based CPU: 10% discount.
		row("4856-B847-F1EB", "2026-11-22T06:00:00Z", `[{"start":0,"usd":0.0000216,"qty":1}]`),
		// A SKU that the catalog does not have.
		row("FFFF-FFFF-FFFF", "2026-11-22T06:00:00Z", `[{"start":0,"usd":1,"qty":1}]`),
	}}, out)
}

func remarshal(in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func TestExportSQL(t *testing.T) {
	q := ExportSQL("proj.billing_export.cloud_pricing_export")
	for _, want := range []string{"`proj.billing_export.cloud_pricing_export`", "MAX(export_time)", "billing_account_price.tiered_rates",
		"usd_amount", "pricing_unit_quantity", ComputeService, RunService, "@account"} {
		if !strings.Contains(q, want) {
			t.Errorf("SQL has no %q:\n%s", want, q)
		}
	}
}

func TestReadExportAndApply(t *testing.T) {
	api := &fakeBQ{}
	if _, err := ReadExport(context.Background(), api, "p", "bad table", ""); err == nil {
		t.Error("a bad table name must fail")
	}
	ex, err := ReadExport(context.Background(), api, "p", "proj.billing_export.cloud_pricing_export", "000000-AAAAAA-000000")
	if err != nil {
		t.Fatal(err)
	}
	if len(api.posts) != 1 || len(api.gets) != 2 {
		t.Fatalf("posts %d gets %v", len(api.posts), api.gets)
	}
	if !strings.Contains(api.gets[0], "location=US") || !strings.Contains(api.gets[1], "pageToken=t2") {
		t.Errorf("gets %v", api.gets)
	}
	params := fmt.Sprint(api.posts[0]["queryParameters"])
	if !strings.Contains(params, "000000-AAAAAA-000000") {
		t.Errorf("parameters %s", params)
	}
	if ex.Time != "2026-11-22T06:00:00Z" || len(ex.Prices) != 4 {
		t.Errorf("export %+v", ex)
	}

	ce, _ := ReadFiles("testdata/ce.0.json")
	rn, _ := ReadFiles("testdata/run.0.json")
	skus, matched, changed := ex.Apply(append(ce, rn...))
	if matched != 3 || changed != 2 { // the spot price is the list price
		t.Errorf("matched %d changed %d", matched, changed)
	}
	b := Parse(skus, GPUTypes())
	approx(t, "account n2d cpu", b.Families["us-central1"]["n2d"].CPU, 0.0192514)
	approx(t, "account n2d spot cpu", b.Families["us-central1"]["n2d"].SpotCPU, 0.0139)
	approx(t, "list n2d gb", b.Families["us-central1"]["n2d"].GB, 0.003686) // no account price: list price
	approx(t, "account run cpu", b.Run["us-central1"].RequestCPU, 0.0000216)
	// Apply must not change the input SKUs.
	if lb := Parse(append(ce, rn...), GPUTypes()); lb.Families["us-central1"]["n2d"].CPU != 0.027502 {
		t.Error("Apply changed the list SKUs")
	}
}

func TestParseExportRowTiers(t *testing.T) {
	p, err := ParseExportRow("X", `[{"start":0,"usd":0,"qty":1},{"start":2000000,"usd":0.4,"qty":1000000}]`)
	if err != nil {
		t.Fatal(err)
	}
	s := SKU{PricingInfo: []PricingInfo{{PricingExpression: Expression{TieredRates: p.Tiers}}}}
	price, free := s.Price()
	approx(t, "price", price, 0.0000004)
	approx(t, "free", free, 2000000)
	if _, err := ParseExportRow("X", "not json"); err == nil {
		t.Error("bad JSON must fail")
	}
}
