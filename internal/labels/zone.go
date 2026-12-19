// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package labels

import "strings"

// ZoneInRegion reports whether zone belongs to region. It accepts the GCE
// form and AWS local zones ("<region>-<suffix>") and the AWS availability
// zone form ("<region><a-z>").
func ZoneInRegion(zone, region string) bool {
	if region == "" || zone == "" || !strings.HasPrefix(zone, region) {
		return false
	}
	rest := zone[len(region):]
	if strings.HasPrefix(rest, "-") {
		return len(rest) > 1
	}
	return len(rest) == 1 && rest[0] >= 'a' && rest[0] <= 'z'
}
