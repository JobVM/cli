// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func scaleSetEvent(ago time.Duration, event, reason string, details map[string]any) map[string]any {
	return map[string]any{"timestamp": ts(ago), "severity": "INFO", "jsonPayload": map[string]any{
		"jobvm_event": 1, "event": event, "reason": reason, "install": "jobvm", "details": details}}
}

const scaleSetCatalog = `{"scale_set_url": "https://github.com/acme", "fleets": {"linux": {"runner": "2cpu-linux-x64", "scale_set": true}}}`

// TestScaleSetsOnlyWithScaleSets: an install with no scale_set fleet has
// no check gcp.scale-sets.
func TestScaleSetsOnlyWithScaleSets(t *testing.T) {
	for _, cat := range []string{"", `{"fleets": {"a": {}}}`} {
		srv := statusServer(t, 200)
		f := healthy(srv.URL)
		if cat != "" {
			withEnv(f, map[string]string{"JOBVM_CATALOG": cat})
		}
		for _, ch := range checker(t, f, srv, nil).Checks() {
			if ch.ID == "gcp.scale-sets" {
				t.Errorf("catalog %q: the check gcp.scale-sets is in the list", cat)
			}
		}
	}
}

func TestScaleSets(t *testing.T) {
	reconnect := func(ago time.Duration) any {
		return scaleSetEvent(ago, "scaleset.reconnect", "poll_stuck", map[string]any{"fleet": "linux", "deadline_s": 75})
	}
	mismatch := scaleSetEvent(time.Hour, "scaleset.labels_mismatch", "update_ignored",
		map[string]any{"fleet": "linux", "scale_set_id": 55, "want": []any{"linux"}, "got": []any{"old-label"}, "tries": 3})
	for _, tc := range []struct {
		name    string
		catalog string
		events  []any
		status  provider.Status
		reason  string
		fix     string
	}{
		{name: "quiet", catalog: scaleSetCatalog, status: provider.Pass, reason: "no label mismatch; 0 forced reconnects"},
		{name: "few reconnects", catalog: scaleSetCatalog, events: []any{reconnect(time.Hour), reconnect(2 * time.Hour)},
			status: provider.Pass, reason: "2 forced reconnects"},
		{name: "many reconnects", catalog: scaleSetCatalog, events: []any{reconnect(time.Hour), reconnect(2 * time.Hour), reconnect(3 * time.Hour)},
			status: provider.Warn, reason: "3 forced reconnects of the scale set listener in 24 h", fix: "egress"},
		{name: "labels mismatch", catalog: scaleSetCatalog, events: []any{mismatch, reconnect(time.Hour)},
			status: provider.Warn, reason: "1 scale set label updates had no effect", fix: "https://jobvm.dev/docs/architecture#fleets-presets-pull-intake-warm-pools"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := statusServer(t, 200)
			f := healthy(srv.URL)
			if tc.catalog != "" {
				withEnv(f, map[string]string{"JOBVM_CATALOG": tc.catalog})
			}
			f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": tc.events})
			r := runCheck(t, checker(t, f, srv, nil), "gcp.scale-sets")
			want(t, r, tc.status, tc.reason)
			if !strings.Contains(r.Fix, tc.fix) {
				t.Errorf("fix %q, want %q in it", r.Fix, tc.fix)
			}
			if tc.name == "labels mismatch" {
				all := strings.Join(r.Details, " | ")
				if !strings.Contains(all, "want labels [linux], GitHub has [old-label]") || !strings.Contains(all, "fleet linux: 1 forced reconnects") {
					t.Errorf("details %v", r.Details)
				}
			}
		})
	}
}
