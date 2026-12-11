// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// newImages gives both runner images a creation day after the new plugin
// flags.
func newImages(f *fakeAPI) {
	f.set("GET", computeAPI+"projects/p1/global/images/family/x", map[string]any{"name": "x-2", "status": "READY", "architecture": "X86_64", "creationTimestamp": "2026-11-29T08:00:00Z"})
	f.set("GET", computeAPI+"projects/p1/global/images/family/a", map[string]any{"name": "a-2", "status": "READY", "architecture": "ARM64", "creationTimestamp": "2026-11-29T08:00:00Z"})
}

func TestEBPFMetrics(t *testing.T) {
	srv := statusServer(t, 200)
	run := func(f *fakeAPI) provider.Result {
		return runCheck(t, checker(t, f, srv, nil), "gcp.ebpf-metrics")
	}

	// The defaults read no image.
	f := healthy(srv.URL)
	want(t, run(f), provider.Pass, "ebpf_metric_hosts = group, ebpf_max_net_series = 200")
	for _, c := range f.calls {
		if strings.Contains(c, "/images/") {
			t.Errorf("the defaults read an image: %s", c)
		}
	}

	// raw: the cardinality warning, also with new images.
	f = healthy(srv.URL, envItem("JOBVM_EBPF_METRIC_HOSTS", "raw"), envItem("JOBVM_EBPF_MAX_NET_SERIES", "500"))
	newImages(f)
	r := run(f)
	want(t, r, provider.Warn, "up to 500 series for each job")
	if strings.Contains(r.Reason, "stops at the start") {
		t.Errorf("new images: %q", r.Reason)
	}

	// raw with the old images of the fake (2026-11-19): the plugin stops.
	f = healthy(srv.URL, envItem("JOBVM_EBPF_METRIC_HOSTS", "raw"))
	r = run(f)
	want(t, r, provider.Warn, "the x64 image x-1 is from 2026-11-19")
	want(t, r, provider.Warn, "the arm64 image a-1")

	// A series cap that is not the default needs the new plugin too.
	f = healthy(srv.URL, envItem("JOBVM_EBPF_MAX_NET_SERIES", "1000"))
	want(t, run(f), provider.Warn, "stops at the start")
	f = healthy(srv.URL, envItem("JOBVM_EBPF_MAX_NET_SERIES", "1000"))
	newImages(f)
	want(t, run(f), provider.Pass, "series cap: 1000")

	// Values that are not valid: the controller uses the defaults.
	want(t, run(healthy(srv.URL, envItem("JOBVM_EBPF_METRIC_HOSTS", "hosts"))), provider.Warn, "is not group or raw")
	want(t, run(healthy(srv.URL, envItem("JOBVM_EBPF_MAX_NET_SERIES", "0"))), provider.Warn, "is not 1 to 20000")
}
