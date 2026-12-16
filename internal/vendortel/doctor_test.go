// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel_test

import (
	"strings"
	"testing"

	"github.com/jobvm/cli/internal/vendortel"
	"github.com/jobvm/cli/provider"
)

// TestDoctorResult: the doctor line of the vendor telemetry is
// information only (never WARN or FAIL). It says on or off, what is sent,
// where, and the setting that turns it off.
func TestDoctorResult(t *testing.T) {
	for _, tc := range []struct {
		env  map[string]string
		want []string
	}{
		{map[string]string{}, []string{"on:", "counts", "random install ID", "license.jobvm.dev", "vendor_telemetry = false"}},
		{map[string]string{"JOBVM_VENDOR_TELEMETRY": "true", "JOBVM_VENDOR_TELEMETRY_URL": "https://t.example/v1/telemetry"}, []string{"on:", "t.example"}},
		{map[string]string{"JOBVM_VENDOR_TELEMETRY": "false"}, []string{"off", "vendor_telemetry = false", "sends no telemetry"}},
		{map[string]string{"JOBVM_VENDOR_TELEMETRY": "off"}, []string{"off"}},
		{map[string]string{"JOBVM_TELEMETRY": "off"}, []string{"off", `telemetry = "off"`}},
	} {
		get := func(k, def string) string {
			if v, ok := tc.env[k]; ok {
				return v
			}
			return def
		}
		r := vendortel.DoctorResult(get, "vendor_telemetry = false")
		if r.Status != provider.Pass {
			t.Errorf("%v: status %s", tc.env, r.Status)
		}
		for _, w := range tc.want {
			if !strings.Contains(r.Reason, w) {
				t.Errorf("%v: no %q in %q", tc.env, w, r.Reason)
			}
		}
	}
}

// TestNoticeText: the start log line names the install ID, not "no IDs",
// and the start times (launch_p50_ms, timeline_p50_ms).
func TestNoticeText(t *testing.T) {
	s := vendortel.Notice(vendortel.Facts{On: true}, vendortel.DefaultURL)
	if strings.Contains(s, "no IDs") || !strings.Contains(s, "one random install ID") || !strings.Contains(s, "VM start times") {
		t.Error(s)
	}
}
