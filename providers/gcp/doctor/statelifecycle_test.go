// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"testing"

	"github.com/jobvm/cli/provider"
)

// stateBucketRules sets the lifecycle rules of the state bucket "sb".
func stateBucketRules(f *fakeAPI, rules ...map[string]any) {
	var rs []any
	for _, r := range rules {
		rs = append(rs, r)
	}
	f.set("GET", storageAPI+"b/sb", map[string]any{"lifecycle": map[string]any{"rule": rs}})
}

func deleteRule(age int, prefixes ...string) map[string]any {
	cond := map[string]any{"age": age}
	if len(prefixes) > 0 {
		cond["matchesPrefix"] = prefixes
	}
	return map[string]any{"action": map[string]any{"type": "Delete"}, "condition": cond}
}

func TestStateLifecycle(t *testing.T) {
	srv := statusServer(t, 200)
	stateEnv := envItem("JOBVM_STATE_BUCKET", "sb")
	cases := []struct {
		name  string
		rules []map[string]any
		want  provider.Status
		sub   string
	}{
		{"module rules", []map[string]any{deleteRule(3, "state/items/"), deleteRule(45, "state/rerun/", "state/maxpar/"), deleteRule(40, "state/claims/")}, provider.Pass, "after 3 days, the usage claims after 40 days, and the re-run records and the max-parallel slot records after 45 days"},
		{"longer ages", []map[string]any{deleteRule(7, "state/items/", "other/"), deleteRule(60, "state/rerun/", "state/claims/", "state/maxpar/")}, provider.Pass, "Delete after 60 days"},
		{"no rules (old module)", nil, provider.Warn, "no Delete rule for state/items/, state/rerun/, state/maxpar/, state/claims/"},
		{"claims rule missing", []map[string]any{deleteRule(3, "state/items/"), deleteRule(45, "state/rerun/", "state/maxpar/")}, provider.Warn, "no Delete rule for state/claims/"},
		// A module before the re-run rule: the re-run records stay.
		{"rerun prefix missing", []map[string]any{deleteRule(3, "state/items/"), deleteRule(40, "state/claims/")}, provider.Warn, "no Delete rule for state/rerun/"},
		{"rule without prefix does not count", []map[string]any{deleteRule(3), deleteRule(45, "state/rerun/", "state/maxpar/"), deleteRule(40, "state/claims/")}, provider.Warn, "state/items/"},
		{"claims rule too short", []map[string]any{deleteRule(3, "state/items/"), deleteRule(45, "state/rerun/", "state/maxpar/"), deleteRule(10, "state/claims/")}, provider.Warn, "before the module age"},
		// The module before the 45-day rule: state/rerun/ in the 3-day
		// rule of state/items/. GCS can delete a record that is not done.
		{"old 3-day rerun rule", []map[string]any{deleteRule(3, "state/items/", "state/rerun/"), deleteRule(45, "state/maxpar/"), deleteRule(40, "state/claims/")}, provider.Warn, "deletes state/rerun/ before the module age"},
		// The module before the max-parallel prefix: the 45-day rule has
		// only state/rerun/. The slot records stay: the same WARN and fix
		// as for the other prefixes.
		{"maxpar prefix missing", []map[string]any{deleteRule(3, "state/items/"), deleteRule(45, "state/rerun/"), deleteRule(40, "state/claims/")}, provider.Warn, "no Delete rule for state/maxpar/"},
		{"maxpar rule too short", []map[string]any{deleteRule(3, "state/items/", "state/maxpar/"), deleteRule(45, "state/rerun/", "state/maxpar/"), deleteRule(40, "state/claims/")}, provider.Warn, "deletes state/maxpar/ before the module age"},
		// The old shared rule stays next to the new rule: the shorter age counts.
		{"old and new rerun rules", []map[string]any{deleteRule(3, "state/items/", "state/rerun/"), deleteRule(45, "state/rerun/", "state/maxpar/"), deleteRule(40, "state/claims/")}, provider.Warn, "Delete after 3 days, shorter than the 45 days of the module"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := healthy(srv.URL, stateEnv)
			stateBucketRules(f, tc.rules...)
			want(t, runCheck(t, checker(t, f, srv, nil), "gcp.state-lifecycle"), tc.want, tc.sub)
		})
	}

	f := healthy(srv.URL, stateEnv)
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.state-lifecycle"), provider.Fail, "not found")
	f.set("GET", storageAPI+"b/sb", &HTTPError{Code: 403, Msg: "denied"})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.state-lifecycle"), provider.Skip, "no permission")
	want(t, runCheck(t, checker(t, healthy(srv.URL), srv, nil), "gcp.state-lifecycle"), provider.Skip, "no JOBVM_STATE_BUCKET")
}
