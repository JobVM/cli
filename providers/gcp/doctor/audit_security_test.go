// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package doctor

// Test of the fix of the CLI security audit of 2026-12-19 (finding
// A-06).

import (
	"context"
	"strings"
	"testing"
)

// A-06: a proxy URL that does not parse must not go into the result: it
// can hold the password of its user part.
func TestAuditProxyURLWithPasswordInResult(t *testing.T) {
	for _, raw := range []string{
		"http://user:s3cr%zzet@proxy.example:3128", // a bad % escape in the password
		"user:s3cr%zzet@10.0.0.5:3128",             // no scheme
	} {
		c := &Checker{F: &Facts{Env: map[string]string{"JOBVM_HTTP_PROXY": raw}}}
		r := c.proxyEgress(context.Background(), &subnet{})
		if strings.Contains(r.Reason, "s3cr") || strings.Contains(r.Reason, "user") {
			t.Fatalf("%s: reason %q has the user part", raw, r.Reason)
		}
		r = c.managedProxyEgress(context.Background(), &subnet{})
		if strings.Contains(r.Reason, "s3cr") || strings.Contains(r.Reason, "user") {
			t.Fatalf("%s: managed reason %q has the user part", raw, r.Reason)
		}
	}
	if got := proxyForReport("http://user:pw@proxy.example:3128"); got != "http://proxy.example:3128" {
		t.Fatalf("proxyForReport: %q", got)
	}
}
