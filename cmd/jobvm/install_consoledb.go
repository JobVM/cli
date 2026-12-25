// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jobvm/cli/providers/gcp/dbprice"
)

// consoleDBCost gives the lines about the console database when the plan makes
// one: the user reads the cost before the apply. The prices are list prices
// with no free quota. With kms_key, a line tells why there is no database.
func consoleDBCost(p planSummary) []string {
	region, limit, noKey := "", int64(0), false
	for _, c := range p.Changes {
		if slices.Equal(c.Actions, []string{"no-op"}) {
			continue
		}
		if strings.HasSuffix(c.Address, "google_firestore_database.console[0]") && slices.Equal(c.Actions, []string{"create"}) {
			region, _ = c.After["location_id"].(string)
		}
		if n, _ := strconv.ParseInt(envValue(c.After, "JOBVM_CONSOLE_DB_DAILY_WRITES"), 10, 64); n > 0 {
			limit = n
		}
		if envValue(c.After, "JOBVM_KMS_KEY") != "" && envValue(c.After, "JOBVM_CONSOLE") == "true" && envValue(c.After, "JOBVM_CONSOLE_DB") == "" {
			noKey = true
		}
	}
	if region == "" && noKey {
		return []string{"This install has kms_key, and the console has no database: a database of JobVM cannot use your key. The console pages read the logs, which is slower."}
	}
	if region == "" {
		return nil
	}
	out := []string{"This plan makes the database of the console (Firestore). To have none, set console_database = \"none\"."}
	r, ok := dbprice.For(region)
	if !ok {
		return append(out, "Its price in "+region+" is not known to this version.")
	}
	out = append(out, fmt.Sprintf("Expected cost in %s for 30 days: %.2f USD with 100 jobs a day, %.2f USD with 1,000, %.2f USD with 10,000.", region, r.Month(100), r.Month(1000), r.Month(10_000)))
	if limit > 0 {
		out = append(out, fmt.Sprintf("Largest cost of its operations for 30 days: about %.2f USD. The limit is %d writes a day (console_database_daily_writes).", r.MaxMonth(limit), limit))
	}
	return out
}

// envValue finds a value in the environment of a Cloud Run service. "": it is
// not there.
func envValue(v any, name string) string {
	switch x := v.(type) {
	case map[string]any:
		if x["name"] == name {
			s, _ := x["value"].(string)
			return s
		}
		for _, y := range x {
			if s := envValue(y, name); s != "" {
				return s
			}
		}
	case []any:
		for _, y := range x {
			if s := envValue(y, name); s != "" {
				return s
			}
		}
	}
	return ""
}
