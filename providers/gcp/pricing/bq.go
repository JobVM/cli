// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pricing

// The Cloud Billing pricing export: a BigQuery table (cloud_pricing_export)
// with the prices of one billing account, also the contract prices and the
// negotiated discounts. The billing account owner turns it on in the
// Billing console (Billing export > Pricing). The export writes the full
// price list about once a day; export_time is the time of a snapshot.
//
// The reader takes the latest snapshot of the Compute Engine and Cloud Run
// SKUs. It puts the account price (billing_account_price, in USD) of each
// SKU into the Catalog API SKU with the same ID, and parses the result as
// usual. A SKU without an account price keeps its list price.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// BigQueryAPI is the root of the BigQuery REST API.
const BigQueryAPI = "https://bigquery.googleapis.com/bigquery/v2/"

// Poster is a JSON client that can also post (doctor.HTTPAPI implements it).
// The reader posts only a query job, which reads the table.
type Poster interface {
	Getter
	Post(ctx context.Context, url string, in, out any) error
}

var exportTableRe = regexp.MustCompile(`^[a-z0-9:.-]+\.[A-Za-z0-9_]+\.[A-Za-z0-9_]+$`)

// ExportSQL is the query for the latest pricing export snapshot of the
// Compute Engine and Cloud Run SKUs. @account is a STRING parameter; an
// empty value means all billing accounts of the table. The snapshot is
// the latest export_time of the last 14 days.
func ExportSQL(table string) string {
	return fmt.Sprintf(`WITH latest AS (
  SELECT MAX(export_time) AS t
  FROM `+"`%[1]s`"+`
  WHERE export_time >= TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL 14 DAY)
    AND (@account = '' OR billing_account_id = @account)
)
SELECT
  sku.id AS sku_id,
  FORMAT_TIMESTAMP('%%FT%%TZ', export_time) AS export_time,
  TO_JSON_STRING(ARRAY(
    SELECT AS STRUCT r.start_usage_amount AS start, CAST(r.usd_amount AS FLOAT64) AS usd, r.pricing_unit_quantity AS qty
    FROM UNNEST(billing_account_price.tiered_rates) r
    ORDER BY r.start_usage_amount)) AS tiers
FROM `+"`%[1]s`"+`, latest
WHERE export_time = latest.t
  AND (@account = '' OR billing_account_id = @account)
  AND service.id IN ('%[2]s', '%[3]s')`, table, ComputeService, RunService)
}

// ExportPrice is the account price of one SKU.
type ExportPrice struct {
	Tiers []Tier
}

// Export is the result of ReadExport.
type Export struct {
	Time   string                 // export_time of the snapshot
	Prices map[string]ExportPrice // SKU ID -> account price
}

type exportTier struct {
	Start float64 `json:"start"`
	USD   float64 `json:"usd"`
	Qty   float64 `json:"qty"`
}

// ParseExportRow turns one result row (sku_id, export_time, tiers JSON)
// into a price. The price of a tier is usd / pricing_unit_quantity.
func ParseExportRow(skuID, tiersJSON string) (ExportPrice, error) {
	var ts []exportTier
	if err := json.Unmarshal([]byte(tiersJSON), &ts); err != nil {
		return ExportPrice{}, fmt.Errorf("SKU %s: tiers: %w", skuID, err)
	}
	var p ExportPrice
	for _, t := range ts {
		q := t.Qty
		if q <= 0 {
			q = 1
		}
		v := t.USD / q
		units := float64(int64(v))
		p.Tiers = append(p.Tiers, Tier{StartUsageAmount: t.Start,
			UnitPrice: Money{Units: strconv.FormatInt(int64(v), 10), Nanos: int64((v-units)*1e9 + 0.5), CurrencyCode: "USD"}})
	}
	return p, nil
}

type bqAnswer struct {
	JobComplete  bool   `json:"jobComplete"`
	PageToken    string `json:"pageToken"`
	JobReference struct {
		ProjectID string `json:"projectId"`
		JobID     string `json:"jobId"`
		Location  string `json:"location"`
	} `json:"jobReference"`
	Rows []struct {
		F []struct {
			V any `json:"v"`
		} `json:"f"`
	} `json:"rows"`
}

// ReadExport reads the latest snapshot of the pricing export table
// (project.dataset.table). project runs the query job (it needs
// roles/bigquery.jobUser there, and roles/bigquery.dataViewer on the
// dataset). account limits the rows to one billing account ("" for all).
func ReadExport(ctx context.Context, api Poster, project, table, account string) (*Export, error) {
	if !exportTableRe.MatchString(table) {
		return nil, fmt.Errorf("pricing table %q: want project.dataset.table", table)
	}
	body := map[string]any{
		"query":         ExportSQL(table),
		"useLegacySql":  false,
		"timeoutMs":     60000,
		"maxResults":    20000,
		"parameterMode": "NAMED",
		"queryParameters": []any{map[string]any{
			"name":           "account",
			"parameterType":  map[string]string{"type": "STRING"},
			"parameterValue": map[string]string{"value": account},
		}},
	}
	var resp bqAnswer
	if err := api.Post(ctx, BigQueryAPI+"projects/"+url.PathEscape(project)+"/queries", body, &resp); err != nil {
		return nil, fmt.Errorf("pricing export query: %w", err)
	}
	ex := &Export{Prices: map[string]ExportPrice{}}
	for page := 0; ; page++ {
		if resp.JobComplete {
			for _, r := range resp.Rows {
				if len(r.F) < 3 {
					continue
				}
				id := fmt.Sprint(r.F[0].V)
				p, err := ParseExportRow(id, fmt.Sprint(r.F[2].V))
				if err != nil {
					return nil, err
				}
				ex.Prices[id] = p
				ex.Time = fmt.Sprint(r.F[1].V)
			}
			if resp.PageToken == "" {
				break
			}
		}
		if page > 100 {
			return nil, errors.New("pricing export query: too many result pages")
		}
		if !resp.JobComplete {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
		ref := resp.JobReference
		u := fmt.Sprintf("%sprojects/%s/queries/%s?timeoutMs=60000&maxResults=20000", BigQueryAPI,
			url.PathEscape(ref.ProjectID), url.PathEscape(ref.JobID))
		if ref.Location != "" {
			u += "&location=" + url.QueryEscape(ref.Location)
		}
		if resp.JobComplete && resp.PageToken != "" {
			u += "&pageToken=" + url.QueryEscape(resp.PageToken)
		}
		resp = bqAnswer{JobReference: ref}
		if err := api.Get(ctx, u, &resp); err != nil {
			return nil, fmt.Errorf("pricing export results: %w", err)
		}
		if resp.JobReference.JobID == "" {
			resp.JobReference = ref
		}
	}
	if len(ex.Prices) == 0 {
		return nil, fmt.Errorf("pricing export %s: no Compute Engine or Cloud Run rows in the last 14 days", table)
	}
	return ex, nil
}

// Apply returns a copy of the SKUs with the account prices of the export.
// It also returns the number of SKUs that got an account price, and the
// number of SKUs whose account price differs from the list price.
func (e *Export) Apply(skus []SKU) (out []SKU, matched, changed int) {
	out = make([]SKU, len(skus))
	for i, s := range skus {
		out[i] = s
		p, ok := e.Prices[s.SKUID]
		if !ok || len(p.Tiers) == 0 || len(s.PricingInfo) == 0 {
			continue
		}
		matched++
		before, _ := s.Price()
		pi := make([]PricingInfo, len(s.PricingInfo))
		copy(pi, s.PricingInfo)
		pi[0].PricingExpression.TieredRates = p.Tiers
		out[i].PricingInfo = pi
		if after, _ := out[i].Price(); !near(before, after) {
			changed++
		}
	}
	return out, matched, changed
}

func near(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d <= 1e-9+1e-6*a
}

// ExportSource is the source text of a book with account prices.
func ExportSource(table, exportTime string) string {
	return strings.TrimSpace(fmt.Sprintf("Cloud Billing pricing export %s (export_time %s), and the Catalog API list prices for SKUs without an account price", table, exportTime))
}
