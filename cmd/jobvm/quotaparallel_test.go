// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// jobvm quota plan reads the regions at the same time, with at most 8
// calls at one time, and the global quotas and the requests one time.
func TestQuotaPlanParallel(t *testing.T) {
	f := newQuotaFake()
	compute := "https://compute.googleapis.com/compute/v1/projects/proj-p1/regions/"
	var regions []string
	for i := range 12 {
		r := fmt.Sprintf("europe-west%d", i+1)
		regions = append(regions, r)
		f.get[compute+r] = map[string]any{"quotas": []any{map[string]any{"metric": "N2D_CPUS", "limit": 100 + i, "usage": 0}}}
	}
	withQuotaFake(t, f, "")
	q := quotaFlags{common: common{provider: "gcp", project: "proj-p1", region: "us-central1", name: "jobvm"},
		maxVMs: 10, vmCPUs: 2, families: "n2d,c4a", overflowRegions: strings.Join(regions, ",")}
	synctest.Test(t, func(t *testing.T) {
		api := &slowAPI{API: f}
		start := time.Now()
		_, over, err := quotaReport(context.Background(), api, q)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, o := range over {
			got = append(got, o.Region)
		}
		if !slices.Equal(got, regions) {
			t.Errorf("regions %q", got)
		}
		seen := map[string]int{}
		for _, u := range api.urls {
			seen[u]++
		}
		for u, n := range seen {
			if n > 1 {
				t.Errorf("%d reads of %s", n, u)
			}
		}
		if api.most > 8 || api.most < 6 {
			t.Errorf("%d calls at the same time, want at most 8", api.most)
		}
		t.Logf("%d calls in %s", len(api.urls), time.Since(start))
		if took := time.Since(start); took > 7*time.Second {
			t.Errorf("took %s for %d calls", took, len(api.urls))
		}
	})

	// The error names the first region of the list that fails.
	delete(f.get, compute+"europe-west3")
	delete(f.get, compute+"europe-west9")
	_, _, err := quotaReport(context.Background(), f, q)
	if err == nil || !strings.HasPrefix(err.Error(), "overflow region europe-west3: read compute quotas (europe-west3): HTTP 404") {
		t.Errorf("error %v", err)
	}
}
