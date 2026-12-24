// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

// A repository that GitHub does not show gives no PASS: the check knows
// nothing about its jobs.
func TestUnreadRepo(t *testing.T) {
	g := &fakeGitHub{tokens: map[string]bool{"cli": true}, routes: map[string]any{
		"/repos/acme/a/actions/runs": map[string]any{"workflow_runs": []any{map[string]any{"id": 1}}},
		"/repos/acme/a/actions/runs/1/jobs": map[string]any{"jobs": []any{
			map[string]any{"id": 1, "status": "completed", "labels": []string{"jobvm/cpu=2"}, "created_at": t0.Add(-time.Hour), "started_at": t0.Add(-59 * time.Minute)},
		}},
	}}
	gc := ghSetup(t, g, provider.Credential{}, []string{"acme/no-such"})
	for _, id := range []string{"gh.stuck", "gh.latency"} {
		r := check(t, gc, id)
		if r.Status != provider.Warn || r.Reason != "cannot read acme/no-such: HTTP 404: Not Found" {
			t.Errorf("%s: %s %q", id, r.Status, r.Reason)
		}
		if !strings.Contains(r.Fix, "check the name in --repo") || strings.Contains(r.Fix, "runs-on") {
			t.Errorf("%s fix: %q", id, r.Fix)
		}
	}
	// The other repository still counts, and the WARN stays.
	gc.Repos = []string{"acme/no-such", "acme/a"}
	r := check(t, gc, "gh.stuck")
	if r.Status != provider.Warn || r.Reason != "cannot read acme/no-such: HTTP 404: Not Found; in the other repositories: 0 jobvm jobs queued, none older than 10m" {
		t.Errorf("stuck: %s %q", r.Status, r.Reason)
	}
	r = check(t, gc, "gh.latency")
	if r.Status != provider.Warn || !strings.Contains(r.Reason, "cannot read acme/no-such") || !strings.Contains(r.Reason, "n=1 p50 60s") || !strings.Contains(r.Fix, "--repo") {
		t.Errorf("latency: %s %q fix %q", r.Status, r.Reason, r.Fix)
	}
	// A token that GitHub refuses: the name in --repo is not the cause.
	gc.CLIToken = "old"
	if r := check(t, gc, "gh.stuck"); r.Status != provider.Warn || !strings.Contains(r.Fix, "gh auth login") {
		t.Errorf("401: %s %q fix %q", r.Status, r.Reason, r.Fix)
	}
}
