// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestOSVScanCheck(t *testing.T) {
	for _, c := range []struct {
		env    map[string]string
		svc    bool
		status provider.Status
		text   string
	}{
		{svc: false, status: provider.Skip, text: "env unknown"},
		{env: map[string]string{}, svc: true, status: provider.Pass, text: "off (default)"},
		{env: map[string]string{"JOBVM_OSV_SCAN": "false"}, svc: true, status: provider.Pass, text: "off (default)"},
		{env: map[string]string{"JOBVM_OSV_SCAN": "true"}, svc: true, status: provider.Warn, text: "no profiles bucket"},
		{env: map[string]string{"JOBVM_OSV_SCAN": "true", "JOBVM_EBPF_UPLOAD_URL": "gs://b/jobs"}, svc: true,
			status: provider.Pass, text: "api.osv.dev"},
	} {
		f := &Facts{Env: c.env}
		if c.svc {
			f.Service = &Service{}
		}
		r := (&Checker{F: f}).osvScan(context.Background())
		if r.Status != c.status || !strings.Contains(r.Reason, c.text) {
			t.Errorf("%v: %v %q", c.env, r.Status, r.Reason)
		}
	}
	// The check is in the list.
	found := false
	for _, ch := range (&Checker{F: &Facts{}}).Checks() {
		found = found || ch.ID == "gcp.osv-scan"
	}
	if !found {
		t.Error("no check gcp.osv-scan")
	}
}
