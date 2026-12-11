// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"strings"
	"testing"
)

// TestEnforceDetail: gcp.license says if degraded mode applies. Unset is
// off, as in the controller (license_enforce defaults to false).
func TestEnforceDetail(t *testing.T) {
	for in, want := range map[string]string{
		"":      "license_enforce: false",
		"false": "license_enforce: false",
		"true":  "license_enforce: true",
		"TRUE":  "license_enforce: true",
		"1":     "license_enforce: true",
		"bogus": "license_enforce: false",
	} {
		if got := enforceDetail(in); !strings.HasPrefix(got, want) {
			t.Errorf("%q: %q", in, got)
		}
	}
}
