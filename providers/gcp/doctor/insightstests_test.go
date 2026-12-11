// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

func TestInsightsTestsCheck(t *testing.T) {
	on := map[string]string{"JOBVM_INSIGHTS_TESTS": "true", "JOBVM_EBPF_UPLOAD_URL": "gs://b/jobs",
		"JOBVM_INSIGHTS_TESTS_TABLE": "p.jobvm_insights.test_results"}
	for _, c := range []struct {
		env    map[string]string
		svc    bool
		status provider.Status
		text   string
	}{
		{svc: false, status: provider.Skip, text: "env unknown"},
		{env: map[string]string{}, svc: true, status: provider.Pass, text: "off (default)"},
		{env: map[string]string{"JOBVM_INSIGHTS_TESTS": "true"}, svc: true, status: provider.Warn, text: "no profiles bucket"},
		{env: map[string]string{"JOBVM_INSIGHTS_TESTS": "true", "JOBVM_EBPF_UPLOAD_URL": "gs://b/jobs"}, svc: true,
			status: provider.Warn, text: "PROJECT.DATASET.TABLE"},
		{env: on, svc: true, status: provider.Pass, text: "internal product names"},
	} {
		f := &Facts{Env: c.env}
		if c.svc {
			f.Service = &Service{}
		}
		r := (&Checker{F: f}).insightsTests(context.Background())
		if r.Status != c.status || !strings.Contains(r.Reason, c.text) {
			t.Errorf("%v: %v %q", c.env, r.Status, r.Reason)
		}
	}
	found := false
	for _, ch := range (&Checker{F: &Facts{}}).Checks() {
		found = found || ch.ID == "gcp.insights-tests"
	}
	if !found {
		t.Error("no check gcp.insights-tests")
	}
}
