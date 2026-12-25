// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

func TestConsoleDBCost(t *testing.T) {
	db := newTFChange("module.jobvm.google_firestore_database.console[0]", "", []string{"create"}, nil, map[string]any{"location_id": "us-central1"})
	run := newTFChange("module.jobvm.google_cloud_run_v2_service.controller", "", []string{"update"}, nil, map[string]any{
		"template": []any{map[string]any{"containers": []any{map[string]any{"env": []any{
			map[string]any{"name": "JOBVM_CONSOLE_DB_DAILY_WRITES", "value": "100000"}}}}}}})
	got := strings.Join(consoleDBCost(planSummary{Changes: []tfChange{db, run}}), "\n")
	for _, want := range []string{"us-central1", "2.26 USD with 10,000", "4.80 USD", "100000 writes a day", `console_database = "none"`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
	db.Actions = []string{"no-op"}
	if got := consoleDBCost(planSummary{Changes: []tfChange{db, run}}); got != nil {
		t.Errorf("a plan that makes no database: %q", got)
	}
	db.Actions, db.After = []string{"create"}, map[string]any{"location_id": "nowhere1"}
	if got := strings.Join(consoleDBCost(planSummary{Changes: []tfChange{db}}), "\n"); !strings.Contains(got, "not known") {
		t.Errorf("a region with no price: %q", got)
	}
}

func TestConsoleDBWithKey(t *testing.T) {
	plan := func(env map[string]string) planSummary {
		var list []any
		for k, v := range env {
			list = append(list, map[string]any{"name": k, "value": v})
		}
		return planSummary{Changes: []tfChange{newTFChange("module.jobvm.google_cloud_run_v2_service.run", "", []string{"update"}, nil, map[string]any{"env": list})}}
	}
	if got := consoleDBCost(plan(map[string]string{"JOBVM_KMS_KEY": "projects/p", "JOBVM_CONSOLE": "true"})); len(got) != 1 || !strings.Contains(got[0], "kms_key") {
		t.Errorf("%q", got)
	}
	for _, env := range []map[string]string{{"JOBVM_KMS_KEY": "projects/p"}, {"JOBVM_CONSOLE": "true"}, {"JOBVM_KMS_KEY": "projects/p", "JOBVM_CONSOLE": "true", "JOBVM_CONSOLE_DB": "firestore://a/b"}} {
		if got := consoleDBCost(plan(env)); got != nil {
			t.Errorf("%v: %q", env, got)
		}
	}
}
