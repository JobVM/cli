// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jobvm/cli/providers/gcp/pricing"
)

// fakePricesAPI serves the Catalog API fixture pages of the pricing
// package, and a pricing export with one hand-made row.
type fakePricesAPI struct {
	t       *testing.T
	queries int
}

func (f *fakePricesAPI) Get(_ context.Context, url string, out any) error {
	var path string
	switch {
	case strings.Contains(url, "services/"+pricing.ComputeService+"/skus"):
		path = "../../providers/gcp/pricing/testdata/ce.0.json"
	case strings.Contains(url, "services/"+pricing.RunService+"/skus"):
		path = "../../providers/gcp/pricing/testdata/run.0.json"
	default:
		f.t.Fatalf("unexpected GET %s", url)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (f *fakePricesAPI) Post(_ context.Context, url string, in, out any) error {
	f.queries++
	if !strings.Contains(url, "bigquery.googleapis.com/bigquery/v2/projects/billing-proj/queries") {
		f.t.Fatalf("unexpected POST %s", url)
	}
	// n2d vCPU (SKU A03E-E620-7389) with a 50% discount.
	ans := `{"jobComplete": true, "jobReference": {"projectId": "billing-proj", "jobId": "j"},
	  "rows": [{"f": [{"v": "A03E-E620-7389"}, {"v": "2026-11-22T06:00:00Z"}, {"v": "[{\"start\":0,\"usd\":0.013751,\"qty\":1}]"}]}]}`
	return json.Unmarshal([]byte(ans), out)
}

func withFakePrices(t *testing.T) *fakePricesAPI {
	f := &fakePricesAPI{t: t}
	old := newPricesAPI
	newPricesAPI = func(context.Context, string) (pricing.Poster, error) { return f, nil }
	t.Cleanup(func() { newPricesAPI = old })
	return f
}

func TestPricesList(t *testing.T) {
	withFakePrices(t)
	var out bytes.Buffer
	code, err := run(context.Background(), []string{"prices", "--region", "us-central1,europe-west1"}, &out)
	if err != nil || code != 0 {
		t.Fatalf("code %d err %v", code, err)
	}
	s := out.String()
	for _, want := range []string{"List prices", "## us-central1", "## europe-west1", "| `n2d-standard-4` | x64 | 4 | 16 | 0.169 |"} {
		if !strings.Contains(s, want) {
			t.Errorf("output has no %q", want)
		}
	}
	if code, err := run(context.Background(), []string{"prices", "--region", "mars-north1"}, &out); err == nil || code != 2 {
		t.Errorf("unknown region: code %d err %v", code, err)
	}
}

func TestPricesExport(t *testing.T) {
	f := withFakePrices(t)
	var out bytes.Buffer
	if code, err := run(context.Background(), []string{"prices", "--pricing-table", "p.d.t"}, &out); err == nil || code != 2 {
		t.Errorf("--pricing-table without --project: code %d err %v", code, err)
	}
	code, err := run(context.Background(), []string{"prices", "--project", "billing-proj", "--pricing-table",
		"billing-proj.billing_export.cloud_pricing_export", "--json"}, &out)
	if err != nil || code != 0 || f.queries != 1 {
		t.Fatalf("code %d err %v queries %d", code, err, f.queries)
	}
	b, err := pricing.ReadJSON(&out)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Families["us-central1"]["n2d"].CPU; got != 0.013751 {
		t.Errorf("account n2d vCPU %v", got)
	}
	if got := b.Families["us-central1"]["n2d"].GB; got != 0.003686 {
		t.Errorf("n2d GB %v (want the list price)", got)
	}
	if !strings.Contains(b.Source, "pricing export") {
		t.Errorf("source %q", b.Source)
	}
}
