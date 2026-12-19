// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
	"time"

	"github.com/jobvm/cli/provider"
)

func stickyImg(name, key, state string, age time.Duration, install string) map[string]any {
	lb := map[string]string{"jobvm": "sticky", "jobvm-sticky": key}
	if state != "" {
		lb["jobvm-sticky-state"] = state
	}
	if install != "" {
		lb[provider.LabelInstall] = install
	}
	return map[string]any{"name": name, "status": "READY", "archiveSizeBytes": "1073741824",
		"labels": lb, "creationTimestamp": ts(age)}
}

func TestStickyCheck(t *testing.T) {
	srv := statusServer(t, 200)
	f := healthy(srv.URL)
	f.set("GET", computeAPI+"projects/p1/global/images", map[string]any{"items": []any{
		stickyImg("a1", "a", "warm", time.Hour, ""), stickyImg("a2", "a", "warm", 2*time.Hour, ""),
		stickyImg("other", "a", "warm", time.Hour, "jobvm-byo"),
	}})
	want(t, runCheck(t, checker(t, f, srv, nil), "gcp.sticky"), provider.Pass, "2 sticky disk images for 1 keys, 2.0 GiB")

	// An old image that is not warm, and a key with too many images.
	f.set("GET", computeAPI+"projects/p1/global/images", map[string]any{"items": []any{
		stickyImg("a1", "a", "warm", time.Hour, ""), stickyImg("a2", "a", "warm", 2*time.Hour, ""),
		stickyImg("a3", "a", "warm", 3*time.Hour, ""), stickyImg("a4", "a", "warm", 4*time.Hour, ""),
		stickyImg("a5", "a", "", 5*time.Hour, ""),
	}})
	r := runCheck(t, checker(t, f, srv, nil), "gcp.sticky")
	want(t, r, provider.Warn, "key a: 5 images")
	want(t, r, provider.Warn, "a5: READY, not warm")
	if !strings.Contains(r.Fix, "sticky_unused_days") {
		t.Errorf("fix %q does not name sticky_unused_days", r.Fix)
	}

	// The project quota IMAGES is almost full.
	f.set("GET", computeAPI+"projects/p1", map[string]any{"quotas": []any{map[string]any{"metric": "IMAGES", "limit": 100, "usage": 99}}})
	rq := runCheck(t, checker(t, f, srv, nil), "gcp.sticky")
	want(t, rq, provider.Warn, "99 of 100 images")
	if !strings.Contains(rq.Fix, "sticky_unused_days") || !strings.Contains(rq.Fix, "sticky_max_repo_gb") {
		t.Errorf("quota fix %q does not name sticky_unused_days and sticky_max_repo_gb", rq.Fix)
	}
}
