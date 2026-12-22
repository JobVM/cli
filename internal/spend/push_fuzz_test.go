// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package spend

import (
	"encoding/base64"
	"encoding/json"
	"testing"
)

// FuzzParsePush reads any budget message. An accepted notice has a budget
// and an amount above 0, and its month and its end can go into JSON.
func FuzzParsePush(f *testing.F) {
	for _, s := range []string{
		`{"budgetDisplayName":"b","costAmount":10.5,"budgetAmount":100,"costIntervalStart":"2026-11-01T07:00:00Z","alertThresholdExceeded":0.5,"currencyCode":"USD"}`,
		`{"budgetDisplayName":"b","costAmount":-1e308,"budgetAmount":1e-300,"costIntervalStart":"9998-12-31T23:59:59Z"}`,
		`{"budgetAmount":0}`, `null`, `[]`,
	} {
		f.Add(s, "1.0", "id")
	}
	f.Fuzz(func(t *testing.T, data, schema, id string) {
		body, _ := json.Marshal(map[string]any{"subscription": "s", "message": map[string]any{"messageId": id,
			"data": base64.StdEncoding.EncodeToString([]byte(data)), "attributes": map[string]string{"budgetId": id, "schemaVersion": schema}}})
		n, _, err := ParsePush(body)
		if err != nil || n.CostIntervalStart.Year() > 9998 {
			return
		}
		if !(n.BudgetAmount > 0) || n.BudgetID == "" && n.BudgetDisplayName == "" {
			t.Fatalf("accepted %+v", n)
		}
		if _, err := json.Marshal(map[string]any{"n": n, "month": n.Month(), "end": n.IntervalEnd()}); err != nil {
			t.Fatalf("notice %q: %v", data, err)
		}
	})
}
