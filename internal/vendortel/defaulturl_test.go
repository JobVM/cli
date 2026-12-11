// SPDX-FileCopyrightText: 2026 The JobVM Authors
// SPDX-License-Identifier: Apache-2.0

package vendortel_test

import (
	"net/url"
	"testing"

	"github.com/jobvm/cli/internal/license"
	"github.com/jobvm/cli/internal/vendortel"
)

// The telemetry endpoint is a path on the license server: one Worker, one
// DNS name (E14). The old default host telemetry.jobvm.dev has no DNS
// record.
func TestDefaultURLOnLicenseHost(t *testing.T) {
	tu, err := url.Parse(vendortel.DefaultURL)
	if err != nil {
		t.Fatal(err)
	}
	lu, _ := url.Parse(license.DefaultURL)
	if tu.Scheme != "https" || tu.Host != lu.Host || tu.Path != "/v1/telemetry" {
		t.Errorf("DefaultURL %s: want https://%s/v1/telemetry", vendortel.DefaultURL, lu.Host)
	}
}

func TestCheckURL(t *testing.T) {
	for u, ok := range map[string]bool{
		vendortel.DefaultURL:             true,
		"https://example.com/t":          true,
		"http://localhost:8080/t":        true,
		"http://127.0.0.1/t":             true,
		"http://[::1]:9/t":               true,
		"http://example.com/t":           false,
		"http://localhost.example.com/t": false,
		"ftp://example.com/t":            false,
		"license.jobvm.dev/v1/telemetry": false,
		"":                               false,
	} {
		if err := vendortel.CheckURL(u); (err == nil) != ok {
			t.Errorf("CheckURL(%q) = %v, want ok %v", u, err, ok)
		}
	}
}
