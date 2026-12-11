// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"
	"testing"

	"github.com/jobvm/cli/provider"
)

// TestLicenseCheckEnforce: hl.license tells if the runner cap applies
// (JOBVM_LICENSE_ENFORCE in the env file). Unset is off, as in the
// controller.
func TestLicenseCheckEnforce(t *testing.T) {
	for v, want := range map[string]string{
		"":      "degraded mode not enforced (license_enforce = false): no runner cap",
		"false": "degraded mode not enforced (license_enforce = false): no runner cap",
		"true":  "degraded mode: at most 2 runners at the same time",
	} {
		c := &checker{file: "jobvm.env", env: map[string]string{"JOBVM_STATE_DIR": t.TempDir(), "JOBVM_LICENSE_ENFORCE": v}}
		r := c.licenseCheck(context.Background())
		if r.Status != provider.Warn || !strings.Contains(r.Reason, want) {
			t.Errorf("%q: %s %q", v, r.Status, r.Reason)
		}
	}
}
