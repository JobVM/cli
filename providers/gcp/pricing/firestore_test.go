// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package pricing

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/providers/gcp/dbprice"
)

func fsSKU(desc, unit string, nanos int64, region string) SKU {
	s := SKU{Description: desc, ServiceRegions: []string{"global"}, PricingInfo: []PricingInfo{{PricingExpression: Expression{UsageUnit: unit, TieredRates: []Tier{{UnitPrice: Money{Nanos: nanos}}}}}}}
	s.GeoTaxonomy.Type, s.GeoTaxonomy.Regions = "REGIONAL", []string{region}
	return s
}

func TestParseFirestore(t *testing.T) {
	skus := []SKU{
		fsSKU("Cloud Firestore Entity Writes Iowa", "count", 900, "us-central1"),
		fsSKU("Cloud Firestore Entity Writes (with free tier) Iowa", "count", 7, "us-central1"),
		fsSKU("Cloud Firestore Entity Writes Iowa (with free tier)", "count", 7, "us-central1"),
		fsSKU("Cloud Firestore Enterprise Write Units Iowa", "count", 7, "us-central1"),
		fsSKU("Cloud Firestore Read Ops Iowa", "count", 300, "us-central1"),
		fsSKU("Cloud Firestore TTL Deletes Iowa", "count", 100, "us-central1"),
		fsSKU("Cloud Firestore Storage Iowa", "GiBy.mo", 150_000_000, "us-central1"),
	}
	got, err := ParseFirestore(skus)
	want := dbprice.Rate{Write: 9e-7, Read: 3e-7, TTLDelete: 1e-7, GiBMonth: 0.15}
	if err != nil || len(got) != 1 || got["us-central1"] != want {
		t.Fatalf("%+v, %v", got, err)
	}
	for name, l := range map[string][]SKU{
		"no price":     nil,
		"a part":       skus[:5],
		"two SKUs":     append(skus, skus[0]),
		"another unit": append(skus[1:], fsSKU("Cloud Firestore Entity Writes Iowa", "GiBy", 900, "us-central1")),
	} {
		if _, err := ParseFirestore(l); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	var b strings.Builder
	if err := WriteFirestoreGo(&b, &Book{Firestore: got, FirestoreDate: "2026-12-24"}); err != nil || !strings.Contains(b.String(), `"us-central1": {Write: 9e-07`) {
		t.Errorf("%v\n%s", err, b.String())
	}
}
