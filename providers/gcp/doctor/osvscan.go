// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"strings"

	"github.com/jobvm/cli/provider"
)

// osvScan shows the state of the opt-in OSV lookup (Terraform osv_scan,
// env JOBVM_OSV_SCAN; docs/telemetry.md "OSV lookup"). With the lookup
// on, the controller sends package names and versions out of the
// project once a day. The check never fails: the setting is a choice.
func (c *Checker) osvScan(_ context.Context) provider.Result {
	if c.F.Service == nil {
		return skip("controller env unknown")
	}
	if c.F.Get("JOBVM_OSV_SCAN", "false") != "true" {
		return pass("off (default): no package name leaves the project; only the license calls of the controller do")
	}
	if !strings.HasPrefix(c.F.Get("JOBVM_EBPF_UPLOAD_URL", ""), "gs://") {
		return warn("set ebpf_profiles_bucket = true, or osv_scan = false",
			"on, but the install has no profiles bucket: there is no job inventory to scan")
	}
	return pass("on: once a day the controller sends the package names and versions of the jobs of the last day to " +
		"api.osv.dev (a public API of Google); results are the events osv.scan and the optimizer rule vulnerable_package")
}
