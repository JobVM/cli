// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func TestGitHubBudget(t *testing.T) {
	ev := func(ago time.Duration, step string) any {
		return map[string]any{"timestamp": ts(ago), "severity": "INFO", "jsonPayload": map[string]any{
			"jobvm_event": 1, "event": "github.budget", "reason": "optional_skipped", "install": "jobvm",
			"details": map[string]any{"step": step, "owner": "acme", "remaining": 900, "limit": 5000, "floor": 1000,
				"reset": "2026-12-01T11:00:00Z"}}}
	}
	for _, tc := range []struct {
		name   string
		events []any
		env    map[string]string
		status provider.Status
		reason string
	}{
		{name: "quiet", status: provider.Pass, reason: "did not act in the last 24 h (JOBVM_GITHUB_OPTIONAL_PCT 20, the default"},
		{name: "reserve-above-20", env: map[string]string{"JOBVM_GITHUB_RESERVE_PCT": "30"},
			status: provider.Pass, reason: "(JOBVM_GITHUB_OPTIONAL_PCT 30, the default"},
		{name: "reserve-off", env: map[string]string{"JOBVM_GITHUB_RESERVE_PCT": "0"},
			status: provider.Pass, reason: "(JOBVM_GITHUB_OPTIONAL_PCT 20, the default"},
		{name: "set", env: map[string]string{"JOBVM_GITHUB_RESERVE_PCT": "30", "JOBVM_GITHUB_OPTIONAL_PCT": "40"},
			status: provider.Pass, reason: "(JOBVM_GITHUB_OPTIONAL_PCT 40)"},
		{name: "off", env: map[string]string{"JOBVM_GITHUB_OPTIONAL_PCT": "0"},
			status: provider.Pass, reason: "the guard is off"},
		// The doctor parses as the controller does (github.OptionalConfig):
		// "00" and "+0" are 0, the guard is off; "040" is 40.
		{name: "off-00", env: map[string]string{"JOBVM_GITHUB_OPTIONAL_PCT": "00"},
			status: provider.Pass, reason: `(JOBVM_GITHUB_OPTIONAL_PCT "00": the guard is off)`},
		{name: "off-plus0", env: map[string]string{"JOBVM_GITHUB_OPTIONAL_PCT": "+0"},
			status: provider.Pass, reason: `(JOBVM_GITHUB_OPTIONAL_PCT "+0": the guard is off)`},
		{name: "leading-zero", env: map[string]string{"JOBVM_GITHUB_OPTIONAL_PCT": "040"},
			status: provider.Pass, reason: "(JOBVM_GITHUB_OPTIONAL_PCT 40)"},
		// The controller does not trim spaces: it refuses " 0" and "30 ".
		{name: "space-optional", env: map[string]string{"JOBVM_GITHUB_OPTIONAL_PCT": " 0"},
			status: provider.Warn, reason: `the controller refuses its settings at the start: JOBVM_GITHUB_OPTIONAL_PCT: want 0 (off) or 10 to 80 (not below JOBVM_GITHUB_RESERVE_PCT), got " 0"`},
		{name: "space-reserve", env: map[string]string{"JOBVM_GITHUB_RESERVE_PCT": "30 "},
			status: provider.Warn, reason: `JOBVM_GITHUB_RESERVE_PCT: want 0 to 50, got "30 "`},
		{name: "below-reserve", env: map[string]string{"JOBVM_GITHUB_OPTIONAL_PCT": "5"},
			status: provider.Warn, reason: "the controller refuses its settings"},
		{name: "acted", events: []any{ev(time.Hour, "spare_check"), ev(2*time.Hour, "swap"), ev(3*time.Hour, "swap")},
			status: provider.Warn, reason: "skipped 3 optional GitHub steps"},
		{name: "old", events: []any{ev(25*time.Hour, "swap")}, status: provider.Pass, reason: "did not act"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := statusServer(t, 200)
			f := healthy(srv.URL)
			f.set("POST", loggingAPI+"entries:list", map[string]any{"entries": tc.events})
			c := checker(t, f, srv, nil)
			for k, v := range tc.env {
				c.F.Env[k] = v
			}
			r := runCheck(t, c, "gcp.github-budget")
			want(t, r, tc.status, tc.reason)
			if tc.name != "acted" {
				return
			}
			all := strings.Join(r.Details, " | ")
			for _, w := range []string{"step spare_check: 1", "step swap: 2", "owner acme: 3", "900 of 5000 calls left (floor 1000)"} {
				if !strings.Contains(all, w) {
					t.Errorf("details %v; want %q", r.Details, w)
				}
			}
			if !strings.Contains(r.Fix, "github-apps") {
				t.Errorf("fix %q", r.Fix)
			}
		})
	}
}
