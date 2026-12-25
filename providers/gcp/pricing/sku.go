// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

// Package pricing reads the Google Cloud list prices from the Cloud Billing
// Catalog API (services/skus), and the prices of a billing account from the
// Cloud Billing pricing export in BigQuery. It turns the SKUs into the price
// tables of the machine package (prices_data.go), into docs/prices.md, and
// into a JSON and a CSV file.
//
// All calls are read-only. The Catalog API needs no IAM role. It needs an
// authenticated caller and the API cloudbilling.googleapis.com enabled in
// the quota project of the caller.
package pricing

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// The Catalog API service IDs.
const (
	ComputeService = "6F81-5844-456A" // Compute Engine
	RunService     = "152E-C115-5142" // Cloud Run
)

// CatalogAPI is the root of the Cloud Billing Catalog API.
const CatalogAPI = "https://cloudbilling.googleapis.com/v1/"

// HoursPerMonth converts a monthly price to an hourly price. Google uses
// 730 hours per month for the monthly disk prices.
const HoursPerMonth = 730

// GiBPerGB converts a price per GB to a price per GiB.
const GiBPerGB = 1.073741824

// Money is the price of one unit.
type Money struct {
	Units        string `json:"units,omitempty"`
	Nanos        int64  `json:"nanos,omitempty"`
	CurrencyCode string `json:"currencyCode,omitempty"`
}

// Float returns the amount.
func (m Money) Float() float64 {
	u, _ := strconv.ParseFloat(m.Units, 64)
	return u + float64(m.Nanos)/1e9
}

// Tier is one price tier: the price applies from StartUsageAmount units.
type Tier struct {
	StartUsageAmount float64 `json:"startUsageAmount"`
	UnitPrice        Money   `json:"unitPrice"`
}

// Expression is the pricing expression of a SKU.
type Expression struct {
	UsageUnit   string `json:"usageUnit"`
	TieredRates []Tier `json:"tieredRates"`
}

// PricingInfo is one price of a SKU. The API returns the current price.
type PricingInfo struct {
	EffectiveTime     string     `json:"effectiveTime,omitempty"`
	PricingExpression Expression `json:"pricingExpression"`
}

// Category of a SKU.
type Category struct {
	ServiceDisplayName string `json:"serviceDisplayName,omitempty"`
	ResourceFamily     string `json:"resourceFamily"`
	ResourceGroup      string `json:"resourceGroup"`
	UsageType          string `json:"usageType"`
}

// SKU is one Catalog API SKU. Only the fields that the parser uses.
type SKU struct {
	SKUID          string        `json:"skuId"`
	Description    string        `json:"description"`
	Category       Category      `json:"category"`
	ServiceRegions []string      `json:"serviceRegions"`
	PricingInfo    []PricingInfo `json:"pricingInfo"`
	// GeoTaxonomy names the region of a SKU whose ServiceRegions is "global"
	// (Firestore).
	GeoTaxonomy struct {
		Type    string   `json:"type,omitempty"`
		Regions []string `json:"regions,omitempty"`
	} `json:"geoTaxonomy,omitzero"`
}

// Unit returns the usage unit ("h", "GiBy.h", "GiBy.mo", "s", "count").
func (s SKU) Unit() string {
	if len(s.PricingInfo) == 0 {
		return ""
	}
	return s.PricingInfo[0].PricingExpression.UsageUnit
}

// Price returns the list price of one unit and the free amount. The price
// is the first tier with a price above 0. The free amount is the start of
// that tier, when the tiers before it are free (for example the first 2
// million Cloud Run requests).
func (s SKU) Price() (price, free float64) {
	if len(s.PricingInfo) == 0 {
		return 0, 0
	}
	for _, t := range s.PricingInfo[0].PricingExpression.TieredRates {
		if p := t.UnitPrice.Float(); p > 0 {
			return p, t.StartUsageAmount
		}
	}
	return 0, 0
}

// Page is one answer of services/skus.
type Page struct {
	SKUs          []SKU  `json:"skus"`
	NextPageToken string `json:"nextPageToken"`
}

// Getter is a read-only JSON client (doctor.HTTPAPI implements it).
type Getter interface {
	Get(ctx context.Context, url string, out any) error
}

// MaxPages limits the pages of one service. Compute Engine has about 34,000
// SKUs (7 pages of 5,000) on 2026-11-22.
const MaxPages = 40

// Fetch reads all SKUs of a service in USD.
func Fetch(ctx context.Context, g Getter, service string) ([]SKU, error) {
	var out []SKU
	tok := ""
	for page := 0; page < MaxPages; page++ {
		u := CatalogAPI + "services/" + url.PathEscape(service) + "/skus?pageSize=5000&currencyCode=USD"
		if tok != "" {
			u += "&pageToken=" + url.QueryEscape(tok)
		}
		var p Page
		if err := g.Get(ctx, u, &p); err != nil {
			return nil, fmt.Errorf("catalog API, service %s: %w", service, err)
		}
		out = append(out, p.SKUs...)
		if tok = p.NextPageToken; tok == "" {
			return out, nil
		}
	}
	return nil, fmt.Errorf("catalog API, service %s: more than %d pages", service, MaxPages)
}

// ReadFiles reads SKU pages (services/skus answers) from JSON files.
func ReadFiles(paths ...string) ([]SKU, error) {
	var out []SKU
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		var pg Page
		if err := json.Unmarshal(b, &pg); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		out = append(out, pg.SKUs...)
	}
	return out, nil
}

// WritePage writes SKUs as one services/skus page.
func WritePage(w io.Writer, skus []SKU) error {
	e := json.NewEncoder(w)
	e.SetIndent("", " ")
	return e.Encode(Page{SKUs: skus})
}

// clean collapses the white space of a SKU description.
func clean(s string) string { return strings.Join(strings.Fields(s), " ") }
