// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel

import (
	"net/url"
	"strings"

	"github.com/jobvm/cli/internal/docsurl"
	"github.com/jobvm/cli/provider"
)

// What is the short text of the daily summary. jobvm init, the doctor,
// the start log line and the console use it (docs/telemetry.md).
const What = "counts, VM start times and one random install ID (no names, no logs, no IP addresses, no costs)"

// DoctorResult is the doctor line of the vendor telemetry
// (gcp.vendor-telemetry, hl.vendor-telemetry). It is information only:
// PASS for on and for off. get reads the controller env with a default.
// off is the setting that turns it off, for example
// "vendor_telemetry = false".
func DoctorResult(get func(key, def string) string, off string) provider.Result {
	switch strings.ToLower(strings.TrimSpace(get("JOBVM_VENDOR_TELEMETRY", "true"))) {
	case "false", "off", "0":
		return provider.Result{Status: provider.Pass, Reason: "off (" + off + "): the controller sends no telemetry"}
	}
	if strings.EqualFold(strings.TrimSpace(get("JOBVM_TELEMETRY", "")), "off") {
		return provider.Result{Status: provider.Pass, Reason: `off (telemetry = "off"): the controller sends no telemetry`}
	}
	host := get("JOBVM_VENDOR_TELEMETRY_URL", DefaultURL)
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	return provider.Result{Status: provider.Pass,
		Reason:  "on: once a day one summary with " + What + " to " + host + "; to turn it off, set " + off,
		Details: []string{docsurl.Links("jobvm telemetry show prints the next payload; docs/telemetry.md lists each field")}}
}
