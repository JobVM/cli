// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// TestAdviceOutcomeView checks the insights view advice_outcome against
// the catalog: Terraform lists the view as a rollup view, the SQL reads
// the detail advice of launch.start (server.adviceDetail), and the event
// names and reasons of the SQL are in the catalog. No BigQuery call.
func TestAdviceOutcomeView(t *testing.T) {
	needSourceRepo(t)
	b, err := os.ReadFile("../../../terraform/insights/advice_outcome.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(b)
	tf, err := os.ReadFile("../../../terraform/insights.tf")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tf), `{ id = "advice_outcome", stage = "rollup",`) {
		t.Error("insights.tf: no rollup view advice_outcome in insights_views")
	}
	for _, s := range []string{"details.advice.score", "details.advice.rank", "INTERVAL 30 DAY"} {
		if !strings.Contains(sql, s) {
			t.Errorf("the view does not read %s", s)
		}
	}
	for _, v := range regexp.MustCompile(`\$\{(\w+)\}`).FindAllStringSubmatch(sql, -1) {
		if v[1] != "dataset" {
			t.Errorf("template variable ${%s}: a rollup view gets ${dataset} only", v[1])
		}
	}
	reasons := map[Name][]Reason{}
	for _, e := range Catalog {
		reasons[e.Name] = e.Reasons
	}
	for _, c := range []struct {
		n Name
		r Reason
	}{{LaunchStart, RuntimeVM}, {LaunchDone, RuntimeVM}, {LaunchFail, Quota}, {LaunchFail, NoCapacity}} {
		if !strings.Contains(sql, "'"+string(c.n)+"'") || !strings.Contains(sql, "'"+string(c.r)+"'") {
			t.Errorf("the view does not name %s / %s", c.n, c.r)
		}
		found := false
		for _, r := range reasons[c.n] {
			found = found || r == c.r
		}
		if !found {
			t.Errorf("catalog: %s has no reason %s", c.n, c.r)
		}
	}
}
