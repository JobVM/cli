// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	gcpdoctor "github.com/jobvm/cli/providers/gcp/doctor"
	"github.com/jobvm/cli/providers/gcp/pricing"
)

// newPricesAPI makes the API client of "jobvm prices". quotaProject is
// billed for the API calls (empty: the project of the credentials). Tests
// replace it.
var newPricesAPI = func(ctx context.Context, quotaProject string) (pricing.Poster, error) {
	return gcpdoctor.NewHTTPAPI(ctx, quotaProject)
}

// pricesCmd is "jobvm prices": the price tables of docs/prices.md for some
// regions, from the Catalog API (list prices), or with --pricing-table
// from the Cloud Billing pricing export (the prices of a billing account).
// A SKU without an account price keeps its list price.
func pricesCmd(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("prices", flag.ContinueOnError)
	regions := fs.String("region", firstEnv("JOBVM_REGION"), "regions, comma-separated (default us-central1)")
	project := fs.String("project", firstEnv("JOBVM_PROJECT", "CLOUDSDK_CORE_PROJECT", "GOOGLE_CLOUD_PROJECT"),
		"project of the BigQuery query job (with --pricing-table), and the quota project of the API calls")
	table := fs.String("pricing-table", "", "pricing export table project.dataset.table (BigQuery, usually cloud_pricing_export)")
	account := fs.String("billing-account", "", "billing account ID in the pricing export (default: all rows of the table)")
	asJSON := fs.Bool("json", false, "print the price book as JSON")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	if *regions == "" {
		*regions = "us-central1"
	}
	var list []string
	for _, r := range strings.Split(*regions, ",") {
		if r = strings.TrimSpace(r); r != "" {
			list = append(list, r)
		}
	}
	if *table != "" && *project == "" {
		return 2, errors.New("--pricing-table needs --project (the project that runs the query job)")
	}
	if *project != "" && !reProjectRead.MatchString(*project) {
		return 2, fmt.Errorf("--project %q: want a Google Cloud project ID", *project)
	}
	api, err := newPricesAPI(ctx, *project)
	if err != nil {
		return 2, err
	}
	var skus []pricing.SKU
	for _, svc := range []string{pricing.ComputeService, pricing.RunService} {
		s, err := pricing.Fetch(ctx, api, svc)
		if err != nil {
			return 1, err
		}
		skus = append(skus, s...)
	}
	kind := "List prices (public prices, without discounts and credits)"
	source := "Cloud Billing Catalog API (services/skus)"
	if *table != "" {
		ex, err := pricing.ReadExport(ctx, api, *project, *table, *account)
		if err != nil {
			fmt.Fprintf(os.Stderr, "jobvm: %v; the tables use the list prices\n", err)
		} else {
			var matched, changed int
			skus, matched, changed = ex.Apply(skus)
			fmt.Fprintf(os.Stderr, "jobvm: pricing export %s (export_time %s): %d SKUs with an account price, %d differ from the list price\n",
				*table, ex.Time, matched, changed)
			kind = "Prices of the billing account from the pricing export; list prices for SKUs without an account price"
			source = pricing.ExportSource(*table, ex.Time)
		}
	}
	b := pricing.Parse(skus, pricing.GPUTypes())
	b.Date = time.Now().UTC().Format("2006-01-02")
	b.Source = source
	if *asJSON {
		return 0, pricing.WriteJSON(out, b)
	}
	for _, r := range list {
		if len(b.Families[r]) == 0 {
			return 2, fmt.Errorf("region %q has no machine prices in the catalog", r)
		}
	}
	return 0, pricing.WriteMarkdown(out, b, list, pricing.DocOptions{PriceKind: kind})
}
